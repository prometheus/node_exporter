// Copyright The Prometheus Authors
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

package collector

import (
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/procfs"
)

func TestZoneinfoCollectorConcurrentUpdate(t *testing.T) {
	fs, err := procfs.NewFS("fixtures/proc")
	if err != nil {
		t.Fatalf("failed to open procfs fixture: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const (
		iterations = 20
		workers    = 16
	)

	for range iterations {
		c := &zoneinfoCollector{
			gaugeMetricDescs:   createGaugeMetricDescriptions(),
			counterMetricDescs: createCounterMetricDescriptions(),
			logger:             logger,
			fs:                 fs,
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, workers)
		protectionCounts := make([]int, workers)

		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start

				ch := make(chan prometheus.Metric)
				done := make(chan struct{})
				go func() {
					defer close(done)
					for m := range ch {
						if strings.Contains(m.Desc().String(), "node_zoneinfo_protection_") {
							protectionCounts[idx]++
						}
					}
				}()

				errs[idx] = c.Update(ch)
				close(ch)
				<-done
			}(i)
		}

		close(start)
		wg.Wait()

		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d: unexpected error: %v", i, errs[i])
			}
			if protectionCounts[i] != 25 {
				t.Fatalf("worker %d: expected 25 protection metrics, got %d", i, protectionCounts[i])
			}
		}
	}
}
