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

//go:build !noedac

package collector

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	edacSubsystem = "edac"
)

var (
	edacMemControllerRE = regexp.MustCompile(`.*devices/system/edac/mc/mc([0-9]*)`)
	edacMemCsrowRE      = regexp.MustCompile(`.*devices/system/edac/mc/mc[0-9]*/csrow([0-9]*)`)
	edacMemChannelRE    = regexp.MustCompile(`ch([0-9]+)_ce_count`)
	edacMemDimmRE       = regexp.MustCompile(`^(?:dimm|rank)([0-9]+)$`)
)

type edacCollector struct {
	logger *slog.Logger
}

func init() {
	registerCollector("edac", defaultEnabled, NewEdacCollector)
}

var (
	edacCeCount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "correctable_errors_total"),
		"Total correctable memory errors.",
		[]string{"controller"}, nil,
	)
	edacUeCount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "uncorrectable_errors_total"),
		"Total uncorrectable memory errors.",
		[]string{"controller"}, nil,
	)
	edacCsRowCECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "csrow_correctable_errors_total"),
		"Total correctable memory errors for this csrow.",
		[]string{"controller", "csrow"}, nil,
	)
	edacCsRowUECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "csrow_uncorrectable_errors_total"),
		"Total uncorrectable memory errors for this csrow.",
		[]string{"controller", "csrow"}, nil,
	)
	edacChannelCECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "channel_correctable_errors_total"),
		"Total correctable memory errors for this channel.",
		[]string{"controller", "csrow", "channel", "dimm_label"}, nil,
	)
	edacChannelUECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "channel_uncorrectable_errors_total"),
		"Total uncorrectable memory errors for this channel.",
		[]string{"controller", "csrow", "channel", "dimm_label"}, nil,
	)
	edacDimmCECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "dimm_correctable_errors_total"),
		"Total correctable memory errors for this DIMM.",
		[]string{"controller", "dimm", "dimm_label"}, nil,
	)
	edacDimmUECount = prometheus.NewDesc(
		prometheus.BuildFQName(namespace, edacSubsystem, "dimm_uncorrectable_errors_total"),
		"Total uncorrectable memory errors for this DIMM. Best effort: errors the "+
			"controller cannot localize to a slot are counted in ue_noinfo_count instead.",
		[]string{"controller", "dimm", "dimm_label"}, nil,
	)
)

// NewEdacCollector returns a new Collector exposing edac stats.
func NewEdacCollector(logger *slog.Logger) (Collector, error) {
	return &edacCollector{
		logger: logger,
	}, nil
}

func edacDimmLabel(csrow, channel string) string {
	label := "unknown"
	labelBytes, err := os.ReadFile(filepath.Join(csrow, "ch"+channel+"_dimm_label"))
	if err != nil {
		return label
	}
	label = strings.TrimSpace(string(labelBytes))
	label = strings.ReplaceAll(label, "#", "")
	label = strings.ReplaceAll(label, "csrow", "_csrow")
	label = strings.ReplaceAll(label, "channel", "_channel")
	return label
}

func (c *edacCollector) Update(ch chan<- prometheus.Metric) error {
	memControllers, err := filepath.Glob(sysFilePath("devices/system/edac/mc/mc[0-9]*"))
	if err != nil {
		return err
	}
	if len(memControllers) == 0 {
		c.logger.Debug("edac collector metrics are not available for this system")
		return ErrNoData
	}
	for _, controller := range memControllers {
		controllerMatch := edacMemControllerRE.FindStringSubmatch(controller)
		if controllerMatch == nil {
			return fmt.Errorf("controller string didn't match regexp: %s", controller)
		}
		controllerNumber := controllerMatch[1]

		value, err := readUintFromFile(filepath.Join(controller, "ce_count"))
		if err != nil {
			return fmt.Errorf("couldn't get ce_count for controller %s: %w", controllerNumber, err)
		}
		ch <- prometheus.MustNewConstMetric(
			edacCeCount, prometheus.CounterValue, float64(value), controllerNumber)

		value, err = readUintFromFile(filepath.Join(controller, "ce_noinfo_count"))
		if err != nil {
			return fmt.Errorf("couldn't get ce_noinfo_count for controller %s: %w", controllerNumber, err)
		}
		ch <- prometheus.MustNewConstMetric(
			edacCsRowCECount, prometheus.CounterValue, float64(value), controllerNumber, "unknown")

		value, err = readUintFromFile(filepath.Join(controller, "ue_count"))
		if err != nil {
			return fmt.Errorf("couldn't get ue_count for controller %s: %w", controllerNumber, err)
		}
		ch <- prometheus.MustNewConstMetric(
			edacUeCount, prometheus.CounterValue, float64(value), controllerNumber)

		value, err = readUintFromFile(filepath.Join(controller, "ue_noinfo_count"))
		if err != nil {
			return fmt.Errorf("couldn't get ue_noinfo_count for controller %s: %w", controllerNumber, err)
		}
		ch <- prometheus.MustNewConstMetric(
			edacCsRowUECount, prometheus.CounterValue, float64(value), controllerNumber, "unknown")

		// Controllers with no csrow* keep their per-location counters in the DIMM
		// layer instead. csrow* wins where both exist: amd64_edac_mod repeats the
		// same counts under rank*, so reading both would double-count.
		csrows, err := filepath.Glob(controller + "/csrow[0-9]*")
		if err != nil {
			return err
		}
		if len(csrows) == 0 {
			if err := c.updateDimms(ch, controller, controllerNumber); err != nil {
				return err
			}
			continue
		}
		for _, csrow := range csrows {
			csrowMatch := edacMemCsrowRE.FindStringSubmatch(csrow)
			if csrowMatch == nil {
				return fmt.Errorf("csrow string didn't match regexp: %s", csrow)
			}
			csrowNumber := csrowMatch[1]

			value, err = readUintFromFile(filepath.Join(csrow, "ce_count"))
			if err != nil {
				return fmt.Errorf("couldn't get ce_count for controller/csrow %s/%s: %w", controllerNumber, csrowNumber, err)
			}
			ch <- prometheus.MustNewConstMetric(
				edacCsRowCECount, prometheus.CounterValue, float64(value), controllerNumber, csrowNumber)

			value, err = readUintFromFile(filepath.Join(csrow, "ue_count"))
			if err != nil {
				return fmt.Errorf("couldn't get ue_count for controller/csrow %s/%s: %w", controllerNumber, csrowNumber, err)
			}
			ch <- prometheus.MustNewConstMetric(
				edacCsRowUECount, prometheus.CounterValue, float64(value), controllerNumber, csrowNumber)

			channelFiles, err := filepath.Glob(csrow + "/ch*_ce_count")
			if err != nil {
				return err
			}
			for _, chFile := range channelFiles {
				match := edacMemChannelRE.FindStringSubmatch(filepath.Base(chFile))
				if match == nil {
					continue
				}
				channelNumber := match[1]
				label := edacDimmLabel(csrow, channelNumber)

				value, err = readUintFromFile(chFile)
				if err != nil {
					return fmt.Errorf("couldn't get ce_count for controller/csrow/channel %s/%s/%s: %w", controllerNumber, csrowNumber, channelNumber, err)
				}
				ch <- prometheus.MustNewConstMetric(
					edacChannelCECount,
					prometheus.CounterValue,
					float64(value),
					controllerNumber,
					csrowNumber,
					channelNumber,
					label,
				)

				value, err = readUintFromFile(filepath.Join(csrow, "ch"+channelNumber+"_ue_count"))
				if err == nil {
					ch <- prometheus.MustNewConstMetric(
						edacChannelUECount,
						prometheus.CounterValue,
						float64(value),
						controllerNumber,
						csrowNumber,
						channelNumber,
						label,
					)
				} else {
					c.logger.Debug("couldn't get ue_count", "controller", controllerNumber, "csrow", csrowNumber, "channel", channelNumber, "err", err)
				}
			}
		}
	}

	return nil
}

// updateDimms reads the DIMM/MEM layer, spelled dimm* or rank* depending on the
// driver. Only populated slots are registered, so the indices are sparse.
func (c *edacCollector) updateDimms(ch chan<- prometheus.Metric, controller, controllerNumber string) error {
	var dimms []string
	for _, pattern := range []string{"/dimm[0-9]*", "/rank[0-9]*"} {
		matches, err := filepath.Glob(controller + pattern)
		if err != nil {
			return err
		}
		dimms = append(dimms, matches...)
	}

	for _, dimm := range dimms {
		match := edacMemDimmRE.FindStringSubmatch(filepath.Base(dimm))
		if match == nil {
			continue
		}
		dimmNumber := match[1]
		label := edacDimmLabelFromDir(dimm)

		value, err := readUintFromFile(filepath.Join(dimm, "dimm_ce_count"))
		if err != nil {
			c.logger.Debug("couldn't get dimm_ce_count", "controller", controllerNumber, "dimm", dimmNumber, "err", err)
			continue
		}
		ch <- prometheus.MustNewConstMetric(
			edacDimmCECount,
			prometheus.CounterValue,
			float64(value),
			controllerNumber,
			dimmNumber,
			label,
		)

		value, err = readUintFromFile(filepath.Join(dimm, "dimm_ue_count"))
		if err != nil {
			c.logger.Debug("couldn't get dimm_ue_count", "controller", controllerNumber, "dimm", dimmNumber, "err", err)
			continue
		}
		ch <- prometheus.MustNewConstMetric(
			edacDimmUECount,
			prometheus.CounterValue,
			float64(value),
			controllerNumber,
			dimmNumber,
			label,
		)
	}

	return nil
}

// edacDimmLabelFromDir returns dimm_label verbatim. Unlike the csrow layer's
// generated ch*_dimm_label, this one is supplied by the platform and names a
// physical slot, so it is kept byte-identical to what dmidecode reports.
func edacDimmLabelFromDir(dimm string) string {
	labelBytes, err := os.ReadFile(filepath.Join(dimm, "dimm_label"))
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(labelBytes))
}
