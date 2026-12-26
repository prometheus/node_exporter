package collector

import (
	"encoding/binary"
	"testing"

	"github.com/mdlayher/netlink"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/procfs"
	"golang.org/x/sys/unix"
)

func appendTestAttribute(data []byte, typ uint16, value []byte) []byte {
	length := 4 + len(value)
	alignedLength := (length + 3) &^ 3

	attr := make([]byte, alignedLength)
	binary.NativeEndian.PutUint16(attr[0:2], uint16(length))
	binary.NativeEndian.PutUint16(attr[2:4], typ)
	copy(attr[4:], value)

	return append(data, attr...)
}

func TestParseNeighbourTableMessage(t *testing.T) {
	data := make([]byte, 4)
	data[0] = unix.AF_INET
	data = appendTestAttribute(data, ndtaName, []byte("arp_cache\x00"))

	config := make([]byte, ndtConfigSize)
	binary.NativeEndian.PutUint32(config[4:8], 5)
	data = appendTestAttribute(data, ndtaConfig, config)

	expectedStats := []uint64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110}
	stats := make([]byte, ndtStatsSize)
	for i, value := range expectedStats {
		binary.NativeEndian.PutUint64(stats[i*8:(i+1)*8], value)
	}
	data = appendTestAttribute(data, ndtaStats, stats)

	msg := netlink.Message{
		Header: netlink.Header{Type: unix.RTM_NEWNEIGHTBL},
		Data:   data,
	}

	table, ok, err := parseNeighbourTableMessage(msg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected a neighbour table to be parsed")
	}

	if table.name != "arp_cache" || table.family != "ipv4" || table.entries != 5 {
		t.Errorf("unexpected table: %+v", table)
	}

	actualStats := []uint64{
		table.stats.allocs, table.stats.destroys, table.stats.hashGrows,
		table.stats.resFailed, table.stats.lookups, table.stats.hits,
		table.stats.rcvProbesMcast, table.stats.rcvProbesUcast,
		table.stats.periodicGCRuns, table.stats.forcedGCRuns,
		table.stats.tableFulls,
	}

	for i, want := range expectedStats {
		if actualStats[i] != want {
			t.Errorf("stats[%d] = %d, want %d", i, actualStats[i], want)
		}
	}
}

func TestParseNeighbourTableMessageSkipsParameterOnlyRecord(t *testing.T) {
	data := make([]byte, 4)
	data[0] = unix.AF_INET
	data = appendTestAttribute(data, ndtaName, []byte("arp_cache\x00"))

	msg := netlink.Message{
		Header: netlink.Header{Type: unix.RTM_NEWNEIGHTBL},
		Data:   data,
	}

	table, ok, err := parseNeighbourTableMessage(msg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatalf("expected parameter-only record to be skipped, got %#v", table)
	}
}

func TestParseNeighbourTableMessageRejectsMalformedAttribute(t *testing.T) {
	data := make([]byte, 4)
	data[0] = unix.AF_INET
	data = append(data, 100, 0, 1, 0)

	msg := netlink.Message{
		Header: netlink.Header{Type: unix.RTM_NEWNEIGHTBL},
		Data:   data,
	}

	_, _, err := parseNeighbourTableMessage(msg)
	if err == nil {
		t.Fatal("expected an error for malformed attribute")
	}
}

func TestParseNeighbourTableMessageRejectsMissingName(t *testing.T) {
	data := make([]byte, 4)
	data[0] = unix.AF_INET

	msg := netlink.Message{
		Header: netlink.Header{Type: unix.RTM_NEWNEIGHTBL},
		Data:   data,
	}

	_, _, err := parseNeighbourTableMessage(msg)
	if err == nil {
		t.Fatal("expected an error when table name is missing")
	}
}

func TestParseNeighbourTableMessageIgnoresUnsupportedFamily(t *testing.T) {
	data := make([]byte, 4)
	data[0] = unix.AF_UNIX

	msg := netlink.Message{
		Header: netlink.Header{Type: unix.RTM_NEWNEIGHTBL},
		Data:   data,
	}

	table, ok, err := parseNeighbourTableMessage(msg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok || table != nil {
		t.Fatal("expected unsupported family to be ignored")
	}
}

func TestAggregateNeighbourUnresolvedDiscards(t *testing.T) {
	netStats := []procfs.NetStat{
		{
			Filename: "arp_cache",
			Stats: map[string][]uint64{
				"unresolved_discards": {1, 2, 3},
				"entries":             {5, 5, 5},
			},
		},
		{
			Filename: "ndisc_cache",
			Stats: map[string][]uint64{
				"unresolved_discards": {4, 5, 6},
			},
		},
		{
			Filename: "other_cache",
			Stats: map[string][]uint64{
				"unresolved_discards": {100},
			},
		},
	}

	got := aggregateNeighbourUnresolvedDiscards(netStats)

	if got["ipv4"] != 6 {
		t.Errorf("IPv4 unresolved_discards = %d, want 6", got["ipv4"])
	}
	if got["ipv6"] != 15 {
		t.Errorf("IPv6 unresolved_discards = %d, want 15", got["ipv6"])
	}
	if _, ok := got["other_cache"]; ok {
		t.Error("unexpected metric for unrelated cache")
	}
}

var neighTestDescs = []*prometheus.Desc{
	neighEntries,
	neighAllocs,
	neighDestroys,
	neighHashGrows,
	neighResFailed,
	neighLookups,
	neighHits,
	neighRcvProbesMcast,
	neighRcvProbesUcast,
	neighPeriodicGCRuns,
	neighForcedGCRuns,
	neighTableFulls,
	neighUnresolvedDiscards,
	neighGCThreshold,
	neighGCInterval,
}

type neighMetricTestCollector struct {
	tables []neighbourTable
	err    error
}

func (c *neighMetricTestCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range neighTestDescs {
		ch <- desc
	}
}

func (c *neighMetricTestCollector) Collect(ch chan<- prometheus.Metric) {
	c.err = (&neighCollector{}).update(ch, c.tables)
}

func TestNeighbourCollectorMetrics(t *testing.T) {
	collector := &neighMetricTestCollector{
		tables: []neighbourTable{
			{
				name:                      "arp_cache",
				family:                    "ipv4",
				entries:                   5,
				stats:                     neighbourTableStats{10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110},
				thresholds:                [3]uint32{128, 512, 1024},
				thresholdsPresent:         [3]bool{true, true, true},
				gcInterval:                30000,
				gcIntervalPresent:         true,
				unresolvedDiscards:        120,
				unresolvedDiscardsPresent: true,
			},
			{
				name:                      "ndisc_cache",
				family:                    "ipv6",
				entries:                   9,
				stats:                     neighbourTableStats{11, 21, 31, 41, 51, 61, 71, 81, 91, 101, 111},
				thresholds:                [3]uint32{128, 512, 1024},
				thresholdsPresent:         [3]bool{true, true, true},
				gcInterval:                30000,
				gcIntervalPresent:         true,
				unresolvedDiscards:        121,
				unresolvedDiscardsPresent: true,
			},
		},
	}

	registry := prometheus.NewRegistry()
	if err := registry.Register(collector); err != nil {
		t.Fatalf("register collector: %v", err)
	}

	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	if collector.err != nil {
		t.Fatalf("generate metrics: %v", collector.err)
	}

	metrics := make(map[string]*dto.MetricFamily, len(families))
	for _, family := range families {
		metrics[family.GetName()] = family
	}

	type expectedMetric struct {
		metricType dto.MetricType
		values     map[string]float64
	}

	expected := map[string]expectedMetric{
		"node_neigh_entries": {
			dto.MetricType_GAUGE, map[string]float64{"ipv4": 5, "ipv6": 9},
		},
		"node_neigh_allocs_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 10, "ipv6": 11},
		},
		"node_neigh_destroys_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 20, "ipv6": 21},
		},
		"node_neigh_hash_grows_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 30, "ipv6": 31},
		},
		"node_neigh_res_failed_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 40, "ipv6": 41},
		},
		"node_neigh_lookups_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 50, "ipv6": 51},
		},
		"node_neigh_hits_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 60, "ipv6": 61},
		},
		"node_neigh_rcv_probes_mcast_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 70, "ipv6": 71},
		},
		"node_neigh_rcv_probes_ucast_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 80, "ipv6": 81},
		},
		"node_neigh_periodic_gc_runs_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 90, "ipv6": 91},
		},
		"node_neigh_forced_gc_runs_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 100, "ipv6": 101},
		},
		"node_neigh_table_fulls_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 110, "ipv6": 111},
		},
		"node_neigh_unresolved_discards_total": {
			dto.MetricType_COUNTER, map[string]float64{"ipv4": 120, "ipv6": 121},
		},
		"node_neigh_gc_interval_seconds": {
			dto.MetricType_GAUGE, map[string]float64{"ipv4": 30, "ipv6": 30},
		},
	}

	if len(metrics) != len(expected)+1 {
		t.Fatalf("got %d metric families, want %d", len(metrics), len(expected)+1)
	}

	for name, want := range expected {
		family, ok := metrics[name]
		if !ok {
			t.Errorf("missing metric family %q", name)
			continue
		}

		if family.GetType() != want.metricType {
			t.Errorf("%s type = %s, want %s", name, family.GetType(), want.metricType)
		}

		if len(family.Metric) != len(want.values) {
			t.Errorf("%s has %d samples, want %d", name, len(family.Metric), len(want.values))
			continue
		}

		for _, metric := range family.Metric {
			labels := make(map[string]string)
			for _, pair := range metric.Label {
				labels[pair.GetName()] = pair.GetValue()
			}

			familyLabel := labels["family"]
			value, exists := want.values[familyLabel]
			if !exists {
				t.Errorf("%s has unexpected family label %q", name, familyLabel)
				continue
			}

			var actual float64
			if want.metricType == dto.MetricType_COUNTER {
				actual = metric.GetCounter().GetValue()
			} else {
				actual = metric.GetGauge().GetValue()
			}

			if actual != value {
				t.Errorf("%s{family=%q} = %v, want %v", name, familyLabel, actual, value)
			}
		}
	}

	thresholdFamily, ok := metrics["node_neigh_gc_threshold"]
	if !ok {
		t.Fatal("missing node_neigh_gc_threshold")
	}
	if thresholdFamily.GetType() != dto.MetricType_GAUGE {
		t.Errorf("GC threshold type = %s, want GAUGE", thresholdFamily.GetType())
	}
	if len(thresholdFamily.Metric) != 6 {
		t.Errorf("GC threshold has %d samples, want 6", len(thresholdFamily.Metric))
	}
}
