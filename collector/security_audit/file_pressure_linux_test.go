//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
)

// TestFileAggregateBeforeRingbuf catches per-I/O transport pressure even with a configured aggregate window.
func TestFileAggregateBeforeRingbuf(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires isolated privileged Linux with host PID namespace")
	}
	file, err := os.CreateTemp(t.TempDir(), "audit-output-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	profile := compatibilityProfile{fileBackend: fileBackendKprobe}
	loaded, err := loadSelectedBPFObjects(moduleFile, true, profile, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 64<<10, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if _, err := configureProcessScope(loaded.objects, []uint32{uint32(os.Getpid())}, moduleFile); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(5 * time.Second).Add(10 * time.Second)
	if err := loaded.collection.Maps["file_aggregate_control_map"].Put(uint32(0), bpfFileAggregateControl{MinWindowNs: uint64(start.UnixNano())}); err != nil {
		t.Fatal(err)
	}
	links, err := attachAuditPrograms(loaded, moduleFile, true, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLinks(links)
	// Repeated writes in one window must accumulate in the kernel without publishing raw I/O.
	for i := 0; i < 512; i++ {
		if _, err := file.Write([]byte("audit record\n")); err != nil {
			t.Fatal(err)
		}
	}
	count, err := ebpf.PossibleCPU()
	if err != nil {
		t.Fatal(err)
	}
	var dropped, emitted uint64
	for key, target := range map[uint32]*uint64{10: &dropped, 4: &emitted} {
		values := make([]uint64, count)
		if err := loaded.objects.Stats.Lookup(key, &values); err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			*target += value
		}
	}
	if emitted != 0 || dropped != 0 {
		t.Fatalf("raw file IO entered shared ring in aggregate mode: file_write_emitted=%d ringbuf_dropped=%d", emitted, dropped)
	}
	closeLinks(links)
	reader, err := ringbuf.NewReader(loaded.objects.Events)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	flusher := newFileAggregateFlusher(loaded, 5*time.Second, 64<<10)
	if err := flusher.step(start.Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	var summaries, operations, bytes uint64
	reader.SetDeadline(time.Now().Add(200 * time.Millisecond))
	for {
		record, err := reader.Read()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeAuditEvent(record.RawSample, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if aggregate, ok := decoded.(aggregateFileRecord); ok {
			flusher.acknowledge()
			if aggregate.Inode == inode && aggregate.EventType == "file_write" {
				summaries++
				operations += aggregate.Operations
				bytes += aggregate.Bytes
			}
		}
	}
	if summaries != 1 || operations != 512 || bytes != 512*uint64(len("audit record\n")) {
		t.Fatalf("idle-window export: summaries=%d operations=%d bytes=%d", summaries, operations, bytes)
	}
	t.Logf("512 writes => %d kernel summary, operations=%d bytes=%d; raw I/O ring events=%d dropped=%d", summaries, operations, bytes, emitted, dropped)
}

// TestFileRawRetainsIndividualIO protects raw mode and proves no implicit self-process filter was added.
func TestFileRawRetainsIndividualIO(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires privileged isolated Linux with host PID namespace")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(t.TempDir(), "raw-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	profile := compatibilityProfile{fileBackend: fileBackendKprobe}
	loaded, err := loadSelectedBPFObjects(moduleFile, true, profile, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if loaded.programs["handle_file_aggregate_flush"] != nil {
		t.Fatal("raw mode loaded the aggregate exporter")
	}
	if _, err := configureProcessScope(loaded.objects, []uint32{uint32(os.Getpid())}, moduleFile); err != nil {
		t.Fatal(err)
	}
	links, err := attachAuditPrograms(loaded, moduleFile, true, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLinks(links)
	for i := 0; i < 512; i++ {
		if _, err := file.Write([]byte("raw\n")); err != nil {
			t.Fatal(err)
		}
	}
	count, err := ebpf.PossibleCPU()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]uint64, count)
	if err := loaded.objects.Stats.Lookup(uint32(4), &values); err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, value := range values {
		total += value
	}
	if total != 512 {
		t.Fatalf("raw mode changed or self filtering introduced: emitted=%d want=512", total)
	}
}
