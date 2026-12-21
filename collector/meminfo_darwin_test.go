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

//go:build !nomeminfo && cgo

package collector

import "testing"

func TestDarwinSwappedPages(t *testing.T) {
	counts := darwinPagerCounts{pageins: 100, pageouts: 20, swapins: 7, swapouts: 3}

	for _, tc := range []struct {
		name    string
		legacy  bool
		wantIn  uint64
		wantOut uint64
	}{
		{name: "legacy reports pager I/O", legacy: true, wantIn: 100, wantOut: 20},
		{name: "swap from compressor segments", legacy: false, wantIn: 7, wantOut: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, out := darwinSwappedPages(counts, tc.legacy)
			if in != tc.wantIn || out != tc.wantOut {
				t.Errorf("darwinSwappedPages(%+v, %t) = %d, %d, want %d, %d", counts, tc.legacy, in, out, tc.wantIn, tc.wantOut)
			}
		})
	}
}
