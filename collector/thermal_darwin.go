// Copyright 2021 The Prometheus Authors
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

//go:build !notherm

package collector

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation -framework Foundation
#include <stdio.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <IOKit/pwr_mgt/IOPM.h>

long systemThermalState(void);

struct ref_with_ret {
    CFDictionaryRef ref;
    IOReturn ret;
};

struct ref_with_ret FetchThermal();

struct ref_with_ret FetchThermal() {
    CFDictionaryRef ref;
    IOReturn ret;
    ret = IOPMCopyCPUPowerStatus(&ref);
    struct ref_with_ret result = {
            ref,
            ret,
    };
    return result;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"log/slog"
	"unsafe"

	"github.com/prometheus/client_golang/prometheus"
)

type thermCollector struct {
	cpuSchedulerLimit typedDesc
	cpuAvailableCPU   typedDesc
	cpuSpeedLimit     typedDesc
	temperature       typedDesc
	state             typedDesc
	logger            *slog.Logger
}

const thermal = "thermal"

// The known states are indexed by NSProcessInfoThermalState. Keep the fallback last.
var thermalStateNames = [...]string{"nominal", "fair", "serious", "critical", "unknown"}

const unknownThermalState = len(thermalStateNames) - 1

// errNoCPUPowerStatus is returned when the system does not report any CPU power
// status. Apple Silicon does not implement IOPMCopyCPUPowerStatus, so this is an
// expected condition on those systems rather than a failure.
var errNoCPUPowerStatus = errors.New("no CPU power status has been recorded")

func init() {
	registerCollector(thermal, defaultEnabled, NewThermCollector)
}

// NewThermCollector returns a collector for macOS thermal and CPU power metrics.
func NewThermCollector(logger *slog.Logger) (Collector, error) {
	return &thermCollector{
		cpuSchedulerLimit: typedDesc{
			desc: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, thermal, "cpu_scheduler_limit_ratio"),
				"Represents the percentage (0-100) of CPU time available. 100% at normal operation. The OS may limit this time for a percentage less than 100%.",
				nil,
				nil),
			valueType: prometheus.GaugeValue,
		},
		cpuAvailableCPU: typedDesc{
			desc: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, thermal, "cpu_available_cpu"),
				"Reflects how many, if any, CPUs have been taken offline. Represented as an integer number of CPUs (0 - Max CPUs).",
				nil,
				nil,
			),
			valueType: prometheus.GaugeValue,
		},
		cpuSpeedLimit: typedDesc{
			desc: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, thermal, "cpu_speed_limit_ratio"),
				"Defines the speed & voltage limits placed on the CPU. Represented as a percentage (0-100) of maximum CPU speed.",
				nil,
				nil,
			),
			valueType: prometheus.GaugeValue,
		},
		temperature: typedDesc{
			desc: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, thermal, "temperature_celsius"),
				"Temperature of the thermal sensor in Celsius.",
				[]string{"sensor"},
				nil,
			),
			valueType: prometheus.GaugeValue,
		},
		state: typedDesc{
			desc: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, thermal, "state"),
				"Whether the system is in the given macOS thermal state (1 for the current state, 0 otherwise). An unrecognized state is reported as unknown.",
				[]string{"state"}, nil,
			),
			valueType: prometheus.GaugeValue,
		},
		logger: logger,
	}, nil
}

func (c *thermCollector) thermalStateIndex(current int) int {
	if current < 0 || current >= unknownThermalState {
		c.logger.Debug("Unknown macOS thermal state", "state", current)
		return unknownThermalState
	}
	return current
}

func (c *thermCollector) Update(ch chan<- prometheus.Metric) error {
	current := c.thermalStateIndex(int(C.systemThermalState()))
	for i, state := range thermalStateNames {
		var active float64
		if i == current {
			active = 1
		}
		ch <- c.state.mustNewConstMetric(active, state)
	}

	cpuPowerStatus, err := fetchCPUPowerStatus()
	switch {
	case err == nil:
		if value, ok := cpuPowerStatus[string(C.kIOPMCPUPowerLimitSchedulerTimeKey)]; ok {
			ch <- c.cpuSchedulerLimit.mustNewConstMetric(float64(value) / 100.0)
		}
		if value, ok := cpuPowerStatus[string(C.kIOPMCPUPowerLimitProcessorCountKey)]; ok {
			ch <- c.cpuAvailableCPU.mustNewConstMetric(float64(value))
		}
		if value, ok := cpuPowerStatus[string(C.kIOPMCPUPowerLimitProcessorSpeedKey)]; ok {
			ch <- c.cpuSpeedLimit.mustNewConstMetric(float64(value) / 100.0)
		}
	case errors.Is(err, errNoCPUPowerStatus):
		// Apple Silicon does not report CPU power status. The temperature
		// sensors collected below are still available, so this must not abort
		// the collector.
		c.logger.Debug("No CPU power status reported by the system, skipping CPU power metrics")
	default:
		return err
	}

	return c.updateTemperatures(ch)
}

func fetchCPUPowerStatus() (map[string]int, error) {
	cfDictRef, _ := C.FetchThermal()
	defer func() {
		if cfDictRef.ref != 0x0 {
			C.CFRelease(C.CFTypeRef(cfDictRef.ref))
		}
	}()

	if C.kIOReturnNotFound == cfDictRef.ret {
		return nil, errNoCPUPowerStatus
	}

	if C.kIOReturnSuccess != cfDictRef.ret {
		return nil, fmt.Errorf("no CPU power status with error code 0x%08x", int(cfDictRef.ret))
	}

	// mapping CFDictionary to map
	cfDict := CFDict(cfDictRef.ref)
	return mappingCFDictToMap(cfDict), nil
}

type CFDict uintptr

func mappingCFDictToMap(dict CFDict) map[string]int {
	if C.CFNullRef(dict) == C.kCFNull {
		return nil
	}
	cfDict := C.CFDictionaryRef(dict)

	var result map[string]int
	count := C.CFDictionaryGetCount(cfDict)
	if count > 0 {
		keys := make([]C.CFTypeRef, count)
		values := make([]C.CFTypeRef, count)
		C.CFDictionaryGetKeysAndValues(cfDict, (*unsafe.Pointer)(unsafe.Pointer(&keys[0])), (*unsafe.Pointer)(unsafe.Pointer(&values[0])))
		result = make(map[string]int, count)
		for i := C.CFIndex(0); i < count; i++ {
			result[mappingCFStringToString(C.CFStringRef(keys[i]))] = mappingCFNumberLongToInt(C.CFNumberRef(values[i]))
		}
	}
	return result
}

// CFStringToString converts a CFStringRef to a string.
func mappingCFStringToString(s C.CFStringRef) string {
	p := C.CFStringGetCStringPtr(s, C.kCFStringEncodingUTF8)
	if p != nil {
		return C.GoString(p)
	}
	length := C.CFStringGetLength(s)
	if length == 0 {
		return ""
	}
	maxBufLen := C.CFStringGetMaximumSizeForEncoding(length, C.kCFStringEncodingUTF8)
	if maxBufLen == 0 {
		return ""
	}
	buf := make([]byte, maxBufLen)
	var usedBufLen C.CFIndex
	_ = C.CFStringGetBytes(s, C.CFRange{0, length}, C.kCFStringEncodingUTF8, C.UInt8(0), C.false, (*C.UInt8)(&buf[0]), maxBufLen, &usedBufLen)
	return SafeBytesToString(buf[:usedBufLen])
}

func mappingCFNumberLongToInt(n C.CFNumberRef) int {
	typ := C.CFNumberGetType(n)
	var long C.long
	C.CFNumberGetValue(n, typ, unsafe.Pointer(&long))
	return int(long)
}
