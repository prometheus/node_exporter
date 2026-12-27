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

//go:build !nocpu

package collector

import (
	"slices"
	"testing"
)

func TestActiveFreeBSDCPUs(t *testing.T) {
	// With SMT disabled, kern.cp_times can still contain slots for all 32 threads.
	smtDisabled := make([]freeBSDCPUTime, 32)
	for i := range 16 {
		smtDisabled[i].user = 1
	}

	for _, tc := range []struct {
		name  string
		times []freeBSDCPUTime
		want  []int
	}{
		{"consecutive", []freeBSDCPUTime{{user: 1}, {nice: 1}}, []int{0, 1}},
		{"sparse", []freeBSDCPUTime{{sys: 1}, {}, {intr: 1}}, []int{0, 2}},
		{"SMT disabled", smtDisabled, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}},
		{"idle only", []freeBSDCPUTime{{idle: 1}}, []int{0}},
		{"trailing empty slots", []freeBSDCPUTime{{user: 1}, {}, {}}, []int{0}},
		{"all empty", []freeBSDCPUTime{{}, {}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []int
			for cpu, times := range activeFreeBSDCPUs(tc.times) {
				if times != tc.times[cpu] {
					t.Errorf("CPU %d got times %+v, want %+v", cpu, times, tc.times[cpu])
				}
				got = append(got, cpu)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got CPU IDs %v, want %v", got, tc.want)
			}
		})
	}
}
