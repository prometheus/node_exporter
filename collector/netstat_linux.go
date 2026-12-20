// Copyright 2015 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build !nonetstat

// Regenerate the explicit descriptor table after a procfs upgrade:
//go:generate go run netstat_descs_gen.go

package collector

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/procfs"
)

const (
	netStatsSubsystem = "netstat"
)

var (
	netStatFields = kingpin.Flag("collector.netstat.fields", "Regexp of fields to return for netstat collector.").Default("^(.*_(InErrors|InErrs)|Ip_Forwarding|Ip(6|Ext)_(InOctets|OutOctets)|Icmp6?_(InMsgs|OutMsgs)|TcpExt_(Listen.*|Syncookies.*|TCPSynRetrans|TCPTimeouts|TCPOFOQueue|TCPRcvQDrop)|Tcp_(ActiveOpens|InSegs|OutSegs|OutRsts|PassiveOpens|RetransSegs|CurrEstab)|Udp6?_(InDatagrams|OutDatagrams|NoPorts|RcvbufErrors|SndbufErrors))$").String()

	// netStatDescs holds the explicit metric descriptors, allocated once at
	// package init (see netstat_descs_linux.go) so collection never calls
	// prometheus.NewDesc per scrape.
	netStatDescs = netStatMetricDescs()
)

type netStatCollector struct {
	proc         procfs.Proc
	fieldPattern *regexp.Regexp
	logger       *slog.Logger
}

func init() {
	registerCollector("netstat", defaultEnabled, NewNetStatCollector)
}

// NewNetStatCollector takes and returns
// a new Collector exposing network stats.
func NewNetStatCollector(logger *slog.Logger) (Collector, error) {
	pattern := regexp.MustCompile(*netStatFields)
	fs, err := procfs.NewFS(*procPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open procfs: %w", err)
	}

	// Network statistics in /proc/net are network namespace local. Reading
	// them via the current process' /proc/self/net keeps the same semantics
	// while allowing the use of the procfs parsers.
	proc, err := fs.Self()
	if err != nil {
		return nil, fmt.Errorf("failed to open /proc/self: %w", err)
	}

	return &netStatCollector{
		proc:         proc,
		fieldPattern: pattern,
		logger:       logger,
	}, nil
}

func (c *netStatCollector) Update(ch chan<- prometheus.Metric) error {
	netStats, err := c.proc.Netstat()
	if err != nil {
		return fmt.Errorf("couldn't get netstats: %w", err)
	}
	snmpStats, err := c.proc.Snmp()
	if err != nil {
		return fmt.Errorf("couldn't get SNMP stats: %w", err)
	}
	snmp6Stats, err := c.proc.Snmp6()
	if err != nil {
		return fmt.Errorf("couldn't get SNMP6 stats: %w", err)
	}

	handled := make(map[string]struct{})
	c.emitStruct(ch, netStats.TcpExt, handled)
	c.emitStruct(ch, netStats.IpExt, handled)
	c.emitStruct(ch, snmpStats.Ip, handled)
	c.emitStruct(ch, snmpStats.Icmp, handled)
	c.emitStruct(ch, snmpStats.IcmpMsg, handled)
	c.emitStruct(ch, snmpStats.Tcp, handled)
	c.emitStruct(ch, snmpStats.Udp, handled)
	c.emitStruct(ch, snmpStats.UdpLite, handled)
	c.emitStruct(ch, snmp6Stats.Ip6, handled)
	c.emitStruct(ch, snmp6Stats.Icmp6, handled)
	c.emitStruct(ch, snmp6Stats.Udp6, handled)
	c.emitStruct(ch, snmp6Stats.UdpLite6, handled)

	if err := c.emitRawStats(ch, handled); err != nil {
		return err
	}

	return nil
}

// emitStruct emits one metric per non-nil field of a procfs netstat/snmp
// statistics struct, using the struct's type name as the protocol name and
// looking up the pre-built descriptor by "<protocol>_<field>".
func (c *netStatCollector) emitStruct(ch chan<- prometheus.Metric, stats any, handled map[string]struct{}) {
	v := reflect.ValueOf(stats)
	protocol := v.Type().Name()

	for i := 0; i < v.NumField(); i++ {
		value, ok := reflect.TypeAssert[*float64](v.Field(i))
		if !ok || value == nil {
			continue
		}

		name := v.Type().Field(i).Name
		key := protocol + "_" + name
		handled[key] = struct{}{}
		desc, ok := netStatDescs[key]
		if !ok {
			continue
		}
		if !c.fieldPattern.MatchString(key) {
			continue
		}

		ch <- prometheus.MustNewConstMetric(desc, prometheus.UntypedValue, *value)
	}
}

type rawNetStat struct {
	protocol string
	name     string
	value    float64
}

// emitRawStats emits counters present in the raw proc files but not populated
// by the procfs structs, preserving metrics that procfs does not parse or model.
func (c *netStatCollector) emitRawStats(ch chan<- prometheus.Metric, handled map[string]struct{}) error {
	netStats, err := readRawNetStatFile(
		procFilePath(fmt.Sprintf("%d/net/netstat", c.proc.PID)),
		parseRawNetStats,
	)
	if err != nil {
		return fmt.Errorf("couldn't get netstats: %w", err)
	}
	c.emitRawNetStats(ch, netStats, handled)

	snmpStats, err := readRawNetStatFile(
		procFilePath(fmt.Sprintf("%d/net/snmp", c.proc.PID)),
		parseRawNetStats,
	)
	if err != nil {
		return fmt.Errorf("couldn't get SNMP stats: %w", err)
	}
	c.emitRawNetStats(ch, snmpStats, handled)

	snmp6Stats, err := readRawNetStatFile(
		procFilePath(fmt.Sprintf("%d/net/snmp6", c.proc.PID)),
		parseRawSNMP6Stats,
	)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("couldn't get SNMP6 stats: %w", err)
	}
	c.emitRawNetStats(ch, snmp6Stats, handled)

	return nil
}

func (c *netStatCollector) emitRawNetStats(ch chan<- prometheus.Metric, stats map[string]rawNetStat, handled map[string]struct{}) {
	for key, stat := range stats {
		if _, ok := handled[key]; ok {
			continue
		}
		if !c.fieldPattern.MatchString(key) {
			continue
		}

		desc, ok := netStatDescs[key]
		if !ok {
			desc = prometheus.NewDesc(
				prometheus.BuildFQName(namespace, netStatsSubsystem, key),
				fmt.Sprintf("Statistic %s.", stat.protocol+stat.name),
				nil, nil,
			)
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.UntypedValue, stat.value)
		handled[key] = struct{}{}
	}
}

func readRawNetStatFile(fileName string, parse func(io.Reader, string) (map[string]rawNetStat, error)) (map[string]rawNetStat, error) {
	file, err := os.Open(fileName)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parse(file, fileName)
}

func parseRawNetStats(r io.Reader, fileName string) (map[string]rawNetStat, error) {
	stats := make(map[string]rawNetStat)
	scanner := bufio.NewScanner(r)

	for scanner.Scan() {
		nameParts := strings.Fields(scanner.Text())
		if len(nameParts) == 0 {
			continue
		}
		if !scanner.Scan() {
			return nil, fmt.Errorf("missing value line in %s", fileName)
		}
		valueParts := strings.Fields(scanner.Text())
		protocol := strings.TrimSuffix(nameParts[0], ":")
		if len(nameParts) != len(valueParts) {
			return nil, fmt.Errorf("mismatch field count in %s: %s", fileName, protocol)
		}
		for i := 1; i < len(nameParts); i++ {
			value, err := strconv.ParseFloat(valueParts[i], 64)
			if err != nil {
				return nil, fmt.Errorf("invalid value %s in %s: %w", valueParts[i], fileName, err)
			}
			key := protocol + "_" + nameParts[i]
			stats[key] = rawNetStat{protocol: protocol, name: nameParts[i], value: value}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

func parseRawSNMP6Stats(r io.Reader, fileName string) (map[string]rawNetStat, error) {
	stats := make(map[string]rawNetStat)
	scanner := bufio.NewScanner(r)

	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		sixIndex := strings.Index(fields[0], "6")
		if sixIndex == -1 {
			continue
		}
		protocol := fields[0][:sixIndex+1]
		name := fields[0][sixIndex+1:]
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return nil, fmt.Errorf("invalid value %s in %s: %w", fields[1], fileName, err)
		}
		key := protocol + "_" + name
		stats[key] = rawNetStat{protocol: protocol, name: name, value: value}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}
