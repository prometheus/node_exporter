package collector

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/mdlayher/netlink"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/procfs"
	"golang.org/x/sys/unix"
)

const (
	ndtaName       uint16 = 1
	ndtaThresh1    uint16 = 2
	ndtaThresh2    uint16 = 3
	ndtaThresh3    uint16 = 4
	ndtaConfig     uint16 = 5
	ndtaStats      uint16 = 7
	ndtaGCInterval uint16 = 8

	ndtStatsSize  = 11 * 8
	ndtConfigSize = 32
)

type neighbourTableStats struct {
	allocs         uint64
	destroys       uint64
	hashGrows      uint64
	resFailed      uint64
	lookups        uint64
	hits           uint64
	rcvProbesMcast uint64
	rcvProbesUcast uint64
	periodicGCRuns uint64
	forcedGCRuns   uint64
	tableFulls     uint64
}

type neighbourTable struct {
	name                      string
	family                    string
	entries                   uint32
	stats                     neighbourTableStats
	thresholds                [3]uint32
	thresholdsPresent         [3]bool
	gcInterval                uint64
	gcIntervalPresent         bool
	unresolvedDiscards        uint64
	unresolvedDiscardsPresent bool
}

type neighCollector struct {
	logger *slog.Logger
}

func init() {
	registerCollector("neigh", defaultDisabled, NewNeighCollector)
}

var (
	neighEntries = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "entries"),
		"Number of entries in the neighbour table.",
		[]string{"family"}, nil,
	)
	neighAllocs = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "allocs_total"),
		"Total number of neighbour entries allocated.",
		[]string{"family"}, nil,
	)
	neighDestroys = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "destroys_total"),
		"Total number of neighbour entries destroyed.",
		[]string{"family"}, nil,
	)
	neighHashGrows = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "hash_grows_total"),
		"Total number of neighbour table hash expansions.",
		[]string{"family"}, nil,
	)
	neighResFailed = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "res_failed_total"),
		"Total number of failed neighbour resolutions.",
		[]string{"family"}, nil,
	)
	neighLookups = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "lookups_total"),
		"Total number of neighbour table lookups.",
		[]string{"family"}, nil,
	)
	neighHits = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "hits_total"),
		"Total number of successful neighbour table lookups.",
		[]string{"family"}, nil,
	)
	neighRcvProbesMcast = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "rcv_probes_mcast_total"),
		"Total number of multicast neighbour probes received.",
		[]string{"family"}, nil,
	)
	neighRcvProbesUcast = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "rcv_probes_ucast_total"),
		"Total number of unicast neighbour probes received.",
		[]string{"family"}, nil,
	)
	neighPeriodicGCRuns = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "periodic_gc_runs_total"),
		"Total number of periodic neighbour table garbage collection runs.",
		[]string{"family"}, nil,
	)
	neighForcedGCRuns = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "forced_gc_runs_total"),
		"Total number of forced neighbour table garbage collection runs.",
		[]string{"family"}, nil,
	)
	neighTableFulls = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "table_fulls_total"),
		"Total number of times the neighbour table was full.",
		[]string{"family"}, nil,
	)
	neighUnresolvedDiscards = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "unresolved_discards_total"),
		"Total number of unresolved neighbour entries discarded.",
		[]string{"family"}, nil,
	)
	neighGCThreshold = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "gc_threshold"),
		"Neighbour table garbage collection threshold.",
		[]string{"family", "threshold"}, nil,
	)
	neighGCInterval = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, "neigh", "gc_interval_seconds"),
		"Neighbour table garbage collection interval in seconds.",
		[]string{"family"}, nil,
	)
)

func NewNeighCollector(logger *slog.Logger) (Collector, error) {
	return &neighCollector{logger: logger}, nil
}

func (c *neighCollector) Update(ch chan<- prometheus.Metric) error {
	tables, err := getNeighbourTables()
	if err != nil {
		return fmt.Errorf("could not get neighbour table statistics: %w", err)
	}

	discards, err := getNeighbourUnresolvedDiscards()
	if err != nil {
		logger := c.logger
		if logger == nil {
			logger = slog.Default()
		}

		logger.Warn("Could not read unresolved neighbour discard counters", "err", err)
	} else {
		for i := range tables {
			if value, ok := discards[tables[i].family]; ok {
				tables[i].unresolvedDiscards = value
				tables[i].unresolvedDiscardsPresent = true
			}
		}
	}

	return c.update(ch, tables)
}

func (c *neighCollector) update(ch chan<- prometheus.Metric, tables []neighbourTable) error {
	for _, table := range tables {
		family := table.family

		ch <- prometheus.MustNewConstMetric(
			neighEntries, prometheus.GaugeValue,
			float64(table.entries), family,
		)

		stats := []struct {
			desc  *prometheus.Desc
			value uint64
		}{
			{neighAllocs, table.stats.allocs},
			{neighDestroys, table.stats.destroys},
			{neighHashGrows, table.stats.hashGrows},
			{neighResFailed, table.stats.resFailed},
			{neighLookups, table.stats.lookups},
			{neighHits, table.stats.hits},
			{neighRcvProbesMcast, table.stats.rcvProbesMcast},
			{neighRcvProbesUcast, table.stats.rcvProbesUcast},
			{neighPeriodicGCRuns, table.stats.periodicGCRuns},
			{neighForcedGCRuns, table.stats.forcedGCRuns},
			{neighTableFulls, table.stats.tableFulls},
		}

		for _, stat := range stats {
			ch <- prometheus.MustNewConstMetric(
				stat.desc, prometheus.CounterValue,
				float64(stat.value), family,
			)
		}

		if table.unresolvedDiscardsPresent {
			ch <- prometheus.MustNewConstMetric(
				neighUnresolvedDiscards, prometheus.CounterValue,
				float64(table.unresolvedDiscards), family,
			)
		}

		for i, threshold := range table.thresholds {
			if table.thresholdsPresent[i] {
				ch <- prometheus.MustNewConstMetric(
					neighGCThreshold, prometheus.GaugeValue,
					float64(threshold), family, strconv.Itoa(i+1),
				)
			}
		}

		if table.gcIntervalPresent {
			ch <- prometheus.MustNewConstMetric(
				neighGCInterval, prometheus.GaugeValue,
				float64(table.gcInterval)/1000, family,
			)
		}
	}

	return nil
}

func getNeighbourTables() ([]neighbourTable, error) {
	conn, err := netlink.Dial(unix.NETLINK_ROUTE, nil)
	if err != nil {
		return nil, fmt.Errorf("open route netlink connection: %w", err)
	}
	defer conn.Close()

	data := make([]byte, 4)
	data[0] = unix.AF_UNSPEC

	messages, err := conn.Execute(netlink.Message{
		Header: netlink.Header{
			Type:  netlink.HeaderType(unix.RTM_GETNEIGHTBL),
			Flags: netlink.Request | netlink.Dump,
		},
		Data: data,
	})
	if err != nil {
		return nil, fmt.Errorf("request neighbour-table statistics: %w", err)
	}

	var tables []neighbourTable

	for i, msg := range messages {
		table, ok, err := parseNeighbourTableMessage(msg)
		if err != nil {
			return nil, fmt.Errorf("parse neighbour-table response %d: %w", i, err)
		}
		if ok {
			tables = append(tables, *table)
		}
	}

	if len(tables) == 0 {
		return nil, fmt.Errorf("no neighbour-table statistics returned by kernel")
	}

	return tables, nil
}

// getNeighbourUnresolvedDiscards reads and aggregates per-CPU unresolved
// neighbour discard counters from /proc/net/stat.
func getNeighbourUnresolvedDiscards() (map[string]uint64, error) {
	fs, err := procfs.NewFS(*procPath)
	if err != nil {
		return nil, fmt.Errorf("create procfs filesystem: %w", err)
	}

	netStats, err := fs.NetStat()
	if err != nil {
		return nil, fmt.Errorf("read network statistics: %w", err)
	}

	return aggregateNeighbourUnresolvedDiscards(netStats), nil
}

// aggregateNeighbourUnresolvedDiscards sums the per-CPU counters for each
// neighbour table. Entries and other table-wide values must not be summed.
func aggregateNeighbourUnresolvedDiscards(netStats []procfs.NetStat) map[string]uint64 {
	discards := make(map[string]uint64)

	for _, netStat := range netStats {
		var family string

		switch netStat.Filename {
		case "arp_cache":
			family = "ipv4"
		case "ndisc_cache":
			family = "ipv6"
		default:
			continue
		}

		values, ok := netStat.Stats["unresolved_discards"]
		if !ok {
			continue
		}

		var total uint64
		for _, value := range values {
			total += value
		}

		discards[family] = total
	}

	return discards
}

func parseNetlinkAttributes(data []byte) (map[uint16][]byte, error) {
	attrs := make(map[uint16][]byte)

	for len(data) > 0 {
		if len(data) < 4 {
			return nil, fmt.Errorf("truncated Netlink attribute header")
		}

		length := int(binary.NativeEndian.Uint16(data[:2]))
		typ := binary.NativeEndian.Uint16(data[2:4]) & 0x3fff

		if length < 4 || length > len(data) {
			return nil, fmt.Errorf("invalid Netlink attribute length: %d", length)
		}
		if _, exists := attrs[typ]; exists {
			return nil, fmt.Errorf("duplicate Netlink attribute: %d", typ)
		}

		attrs[typ] = data[4:length]

		alignedLength := (length + 3) &^ 3
		if alignedLength > len(data) {
			if length == len(data) {
				break
			}
			return nil, fmt.Errorf("invalid Netlink attribute alignment")
		}

		data = data[alignedLength:]
	}

	return attrs, nil
}

func readNeighbourUint32(data []byte) (uint32, error) {
	if len(data) < 4 {
		return 0, fmt.Errorf("expected 4-byte integer, got %d bytes", len(data))
	}
	return binary.NativeEndian.Uint32(data[:4]), nil
}

func readNeighbourUint64(data []byte) (uint64, error) {
	if len(data) < 8 {
		return 0, fmt.Errorf("expected 8-byte integer, got %d bytes", len(data))
	}
	return binary.NativeEndian.Uint64(data[:8]), nil
}

func parseNeighbourTableMessage(msg netlink.Message) (*neighbourTable, bool, error) {
	if uint16(msg.Header.Type) != unix.RTM_NEWNEIGHTBL {
		return nil, false, nil
	}
	if len(msg.Data) < 4 {
		return nil, false, fmt.Errorf("neighbour-table message payload too short")
	}

	var family string
	switch msg.Data[0] {
	case unix.AF_INET:
		family = "ipv4"
	case unix.AF_INET6:
		family = "ipv6"
	default:
		return nil, false, nil
	}

	attrs, err := parseNetlinkAttributes(msg.Data[4:])
	if err != nil {
		return nil, false, fmt.Errorf("parse neighbour-table attributes: %w", err)
	}

	nameData, exists := attrs[ndtaName]
	if !exists {
		return nil, false, fmt.Errorf("neighbour table name missing")
	}

	name := strings.TrimRight(string(nameData), "\x00")
	if name == "" {
		return nil, false, fmt.Errorf("neighbour table name is empty")
	}

	config, hasConfig := attrs[ndtaConfig]
	stats, hasStats := attrs[ndtaStats]

	if !hasConfig && !hasStats {
		return nil, false, nil
	}
	if !hasConfig || !hasStats {
		return nil, false, fmt.Errorf("incomplete neighbour-table response for %s", name)
	}
	if len(config) < ndtConfigSize {
		return nil, false, fmt.Errorf("invalid neighbour-table config size: %d", len(config))
	}
	if len(stats) < ndtStatsSize {
		return nil, false, fmt.Errorf("invalid neighbour-table stats size: %d", len(stats))
	}

	table := &neighbourTable{
		name:    name,
		family:  family,
		entries: binary.NativeEndian.Uint32(config[4:8]),
	}

	values := []*uint64{
		&table.stats.allocs,
		&table.stats.destroys,
		&table.stats.hashGrows,
		&table.stats.resFailed,
		&table.stats.lookups,
		&table.stats.hits,
		&table.stats.rcvProbesMcast,
		&table.stats.rcvProbesUcast,
		&table.stats.periodicGCRuns,
		&table.stats.forcedGCRuns,
		&table.stats.tableFulls,
	}

	for i, destination := range values {
		*destination = binary.NativeEndian.Uint64(stats[i*8 : (i+1)*8])
	}

	for i, attrID := range []uint16{ndtaThresh1, ndtaThresh2, ndtaThresh3} {
		if value, ok := attrs[attrID]; ok {
			threshold, err := readNeighbourUint32(value)
			if err != nil {
				return nil, false, fmt.Errorf("invalid GC threshold %d: %w", i+1, err)
			}
			table.thresholds[i] = threshold
			table.thresholdsPresent[i] = true
		}
	}

	if value, ok := attrs[ndtaGCInterval]; ok {
		table.gcInterval, err = readNeighbourUint64(value)
		if err != nil {
			return nil, false, fmt.Errorf("invalid GC interval: %w", err)
		}
		table.gcIntervalPresent = true
	}

	return table, true, nil
}
