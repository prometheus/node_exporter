//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

var statNames = []string{
	"process_emitted",
	"inet_csk_accept_emitted",
	"file_open_emitted",
	"file_read_emitted",
	"file_write_emitted",
	"file_close_emitted",
	"unlink_emitted",
	"signal_send_emitted",
	"exec_argv_truncated",
	"filtered",
	"ringbuf_dropped",
}

type inspectedKernel struct {
	release string
	arch    string
	types   *btf.Spec
	inetABI inetCSKAcceptABI
}

// Start validates and activates the security audit runtime before returning its lifecycle handle.
func Start(parent context.Context, raw Config, logger *log.Logger) (*Runner, error) {
	if parent == nil {
		parent = context.Background()
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}

	ctx, cancel := context.WithCancel(parent)
	runner := newRunner(cancel)
	ready := make(chan error, 1)
	go func() {
		runner.finish(run(ctx, raw, logger, ready))
	}()
	if err := <-ready; err != nil {
		cancel()
		<-runner.done
		return nil, err
	}
	return runner, nil
}

// run owns all activated kernel and output resources until cancellation or a terminal error.
func run(ctx context.Context, raw Config, logger *log.Logger, ready chan<- error) (runErr error) {
	readySent := false
	defer func() {
		if !readySent {
			ready <- runErr
		} else if runErr != nil {
			logger.Printf("ERROR security_audit runtime stopped: %v", runErr)
		}
	}()

	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	kernel, err := inspectKernel(cfg.modules)
	if err != nil {
		return err
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		return fmt.Errorf("remove memlock limit: %w", err)
	}
	preferredProfile := selectCompatibility(kernel, cfg.modules)
	profile := preferredProfile
	btfFunctions := cfg.modules.btfFunctionNames(preferredProfile)
	btfFunctionText := "none"
	if len(btfFunctions) > 0 {
		btfFunctionText = strings.Join(btfFunctions, ",")
	}
	logger.Printf("security_audit kernel check passed: release=%s arch=%s minimum=5.10 btf=true trampoline=%t enabled_modules=%s btf_functions=%s",
		kernel.release, kernel.arch, preferredProfile.trampolineAvailable,
		strings.Join(cfg.modules.names(), ","), btfFunctionText)
	if preferredProfile.trampolineError != "" {
		logger.Printf("security_audit capability fallback: trampoline=false reason=%q file_backend=%s network_backend=%s",
			compactErrorText(preferredProfile.trampolineError), preferredProfile.fileBackend,
			preferredProfile.networkBackend)
	}

	var loaded *loadedAuditObjects
	var links []link.Link
	var resolved []processSnapshot
	var activationErrors []string
	for _, candidate := range backendCandidates(preferredProfile, cfg.modules) {
		if err := ctx.Err(); err != nil {
			return err
		}
		candidateLoaded, loadErr := loadSelectedBPFObjects(cfg.modules, len(cfg.pids) > 0, candidate,
			ebpf.CollectionOptions{Programs: ebpf.ProgramOptions{KernelTypes: kernel.types}})
		if loadErr != nil {
			activationErrors = append(activationErrors, fmt.Sprintf("load(file=%s,network=%s): %s",
				candidate.fileBackend, candidate.networkBackend, compactErrorText(loadErr.Error())))
			continue
		}
		candidateResolved, configureErr := configureProcessScope(candidateLoaded.objects, cfg.pids, cfg.modules)
		if configureErr != nil {
			candidateLoaded.Close()
			return configureErr
		}
		candidateLinks, attachErr := attachAuditPrograms(candidateLoaded, cfg.modules,
			len(cfg.pids) > 0, candidate)
		if attachErr != nil {
			candidateLoaded.Close()
			activationErrors = append(activationErrors, fmt.Sprintf("attach(file=%s,network=%s): %s",
				candidate.fileBackend, candidate.networkBackend, compactErrorText(attachErr.Error())))
			continue
		}
		// Refresh after fork is attached so processes created during activation are also seeded.
		candidateResolved, configureErr = configureProcessScope(candidateLoaded.objects, cfg.pids, cfg.modules)
		if configureErr != nil {
			closeLinks(candidateLinks)
			candidateLoaded.Close()
			return configureErr
		}
		profile = candidate
		loaded = candidateLoaded
		links = candidateLinks
		resolved = candidateResolved
		break
	}
	if loaded == nil {
		return fmt.Errorf("unsupported_capability release=%s arch=%s candidates_exhausted=true errors=%q",
			kernel.release, kernel.arch, compactErrorText(strings.Join(activationErrors, "; ")))
	}
	defer loaded.Close()
	defer closeLinks(links)
	objects := loaded.objects
	if profile.fileBackend != preferredProfile.fileBackend || profile.networkBackend != preferredProfile.networkBackend {
		logger.Printf("security_audit capability fallback selected: preferred_file_backend=%s preferred_network_backend=%s file_backend=%s network_backend=%s prior_errors=%q",
			preferredProfile.fileBackend, preferredProfile.networkBackend,
			profile.fileBackend, profile.networkBackend,
			compactErrorText(strings.Join(activationErrors, "; ")))
	}

	output, err := openOutput(cfg.output, cfg.outputMaxSize)
	if err != nil {
		return err
	}
	defer output.Close()

	if len(cfg.pids) == 0 {
		logger.Printf("WARNING security_audit starting: enabled_modules=%s pid_filter=disabled scope=all_processes output=%s",
			strings.Join(cfg.modules.names(), ","), cfg.output)
	} else {
		logger.Printf("security_audit starting: enabled_modules=%s pid_filter=enabled roots=%v resolved=%v inherit_descendants=true output=%s",
			strings.Join(cfg.modules.names(), ","), cfg.pids, snapshotPIDs(resolved), cfg.output)
	}
	logger.Printf("security_audit attached: %s file_backend=%s network_backend=%s file_rw_mode=%s file_rw_aggregate_interval=%s",
		moduleAttachmentSummary(cfg.modules, len(cfg.pids) > 0), profile.fileBackend,
		profile.networkBackend, cfg.fileRWMode,
		aggregateIntervalText(cfg.fileRWAggregateInterval))

	reader, err := ringbuf.NewReader(objects.Events)
	if err != nil {
		return fmt.Errorf("open events RingBuffer: %w", err)
	}
	defer reader.Close()
	var aggregator *fileAggregator
	if cfg.modules.enabled(moduleFile) && cfg.fileRWMode == "aggregate" {
		aggregator = newFileAggregator(cfg.fileRWAggregateInterval)
	}

	var ticker *time.Ticker
	var statsChannel <-chan time.Time
	if cfg.statsInterval > 0 {
		ticker = time.NewTicker(cfg.statsInterval)
		defer ticker.Stop()
		statsChannel = ticker.C
	}
	ready <- nil
	readySent = true

	for {
		select {
		case <-ctx.Done():
			if aggregator != nil {
				if err := aggregator.flushAll(output); err != nil {
					return err
				}
			}
			logStats(logger, objects.Stats)
			return nil
		case <-statsChannel:
			logStats(logger, objects.Stats)
		default:
		}

		reader.SetDeadline(time.Now().Add(500 * time.Millisecond))
		record, err := reader.Read()
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				if aggregator != nil {
					if err := aggregator.flushCompleted(output, time.Now()); err != nil {
						return err
					}
				}
				continue
			}
			if errors.Is(err, ringbuf.ErrClosed) {
				if aggregator != nil {
					return aggregator.flushAll(output)
				}
				return nil
			}
			return fmt.Errorf("read events RingBuffer: %w", err)
		}

		decoded, err := decodeAuditEvent(record.RawSample, time.Now())
		if err != nil {
			logger.Printf("security_audit discarded malformed event: %v", err)
			continue
		}
		if aggregator != nil {
			if fileRecord, ok := decoded.(fileIORecord); ok {
				aggregator.add(fileRecord)
				if err := aggregator.flushCompleted(output, time.Now()); err != nil {
					return err
				}
				continue
			}
		}
		if err := writeRecord(output, decoded); err != nil {
			return fmt.Errorf("write audit event: %w", err)
		}
	}
}

// compactErrorText keeps verifier diagnostics actionable without emitting thousands of lines in a
// single startup record. The complete error is still returned by lower-level tests when needed.
func compactErrorText(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	const maximum = 512
	if len(value) > maximum {
		return value[:maximum] + "..."
	}
	return value
}

// inspectKernel enforces the Linux 5.10 baseline and loads BTF before any audit object. Backend
// selection happens after memlock adjustment because its trampoline check loads a disposable probe.
func inspectKernel(modules moduleSet) (inspectedKernel, error) {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		return inspectedKernel{}, fmt.Errorf("unsupported_kernel release=unknown required=\"Linux >= 5.10 with BTF\": %w", err)
	}
	release := utsRelease(uts.Release[:])
	version, err := parseKernelVersion(release)
	if err != nil || !version.supported() {
		return inspectedKernel{}, fmt.Errorf("unsupported_kernel release=%s required=\"Linux >= 5.10 with BTF\"", release)
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return inspectedKernel{}, fmt.Errorf("unsupported_arch release=%s arch=%s supported=amd64,arm64", release, arch)
	}

	kernelTypes, err := btf.LoadKernelSpec()
	if err != nil {
		return inspectedKernel{}, fmt.Errorf("btf_unavailable release=%s error=%q", release, fmt.Sprintf("load kernel BTF: %v", err))
	}
	inetABI := inetCSKAcceptUnknown
	if modules.enabled(moduleNetwork) {
		var function *btf.Func
		if err := kernelTypes.TypeByName("inet_csk_accept", &function); err == nil {
			// An unknown or vendor-modified ABI can still use the return-value-only kretprobe
			// backend. Only a recognized shape is eligible for the preferred fexit backend.
			if classified, classifyErr := classifyInetCSKAccept(function); classifyErr == nil {
				inetABI = classified
			}
		}
	}
	return inspectedKernel{release: release, arch: arch, types: kernelTypes, inetABI: inetABI}, nil
}

// utsRelease converts the kernel's NUL-terminated release byte array.
func utsRelease(value []byte) string {
	if index := strings.IndexByte(string(value), 0); index >= 0 {
		value = value[:index]
	}
	return string(value)
}

// configureProcessScope seeds process context, PID descendants, and the filter flag.
func configureProcessScope(objects bpfObjects, roots []uint32, modules moduleSet) ([]processSnapshot, error) {
	snapshots, err := scanProcessTree("/proc")
	if err != nil {
		return nil, err
	}
	selected, err := selectProcessScope(snapshots, roots)
	if err != nil {
		return nil, err
	}

	one := uint8(1)
	for _, snapshot := range selected {
		context := bpfProcessContext{
			Ppid: snapshot.ppid,
			Uid:  snapshot.uid,
			Gid:  snapshot.gid,
		}
		copyCString(context.Comm[:], snapshot.comm)
		copyCString(context.Executable[:], snapshot.executable)
		if err := objects.ProcessContexts.Put(snapshot.pid, context); err != nil {
			return nil, fmt.Errorf("seed process context PID %d: %w", snapshot.pid, err)
		}
		if len(roots) > 0 {
			if err := objects.AllowedPids.Put(snapshot.pid, one); err != nil {
				return nil, fmt.Errorf("allow PID %d: %w", snapshot.pid, err)
			}
		}
	}

	filterEnabled := uint32(0)
	if len(roots) > 0 {
		filterEnabled = 1
	}
	runtimeConfig := bpfRuntimeConfig{PidFilterEnabled: filterEnabled, EnabledModules: uint32(modules),
		SyscallIds: auditSyscallNumbers()}
	if err := objects.ConfigMap.Put(uint32(0), runtimeConfig); err != nil {
		return nil, fmt.Errorf("configure PID filter: %w", err)
	}
	return selected, nil
}

// copyCString safely copies Go text into a generated fixed-size C char array.
func copyCString(destination []int8, value string) {
	limit := len(value)
	if limit >= len(destination) {
		limit = len(destination) - 1
	}
	for index := 0; index < limit; index++ {
		destination[index] = int8(value[index])
	}
}

// attachAuditPrograms installs exactly the programs selected by the compatibility profile and
// rolls back every prior link if a required hook is unavailable.
func attachAuditPrograms(loaded *loadedAuditObjects, modules moduleSet, pidScopeEnabled bool,
	profile compatibilityProfile) ([]link.Link, error) {
	links := make([]link.Link, 0, 24)
	attach := func(hook, programName string, operation func(*ebpf.Program) (link.Link, error)) error {
		program, err := loaded.program(programName)
		if err != nil {
			closeLinks(links)
			return err
		}
		attached, err := operation(program)
		if err != nil {
			closeLinks(links)
			return fmt.Errorf("attach %s: %w", hook, err)
		}
		links = append(links, attached)
		return nil
	}

	if modules.enabled(moduleProc) || pidScopeEnabled {
		if err := attach("raw_tracepoint/sched_process_fork", "handle_process_fork", func(program *ebpf.Program) (link.Link, error) {
			return link.AttachRawTracepoint(link.RawTracepointOptions{Name: "sched_process_fork", Program: program})
		}); err != nil {
			return nil, err
		}
	}
	if modules.enabled(moduleProc) {
		if err := attach("tracepoint/sched/sched_process_exec", "handle_process_exec", func(program *ebpf.Program) (link.Link, error) {
			return link.Tracepoint("sched", "sched_process_exec", program, nil)
		}); err != nil {
			return nil, err
		}
	}
	if modules.enabled(moduleProc) || pidScopeEnabled {
		if err := attach("tracepoint/sched/sched_process_exit", "handle_process_exit", func(program *ebpf.Program) (link.Link, error) {
			return link.Tracepoint("sched", "sched_process_exit", program, nil)
		}); err != nil {
			return nil, err
		}
	}
	if modules.enabled(moduleNetwork) {
		var err error
		switch profile.networkBackend {
		case networkBackendFexitV2:
			err = attach("fexit/inet_csk_accept(v2)", "handle_inet_csk_accept_v2", func(program *ebpf.Program) (link.Link, error) {
				return link.AttachTracing(link.TracingOptions{Program: program})
			})
		case networkBackendFexitV4:
			err = attach("fexit/inet_csk_accept(v4)", "handle_inet_csk_accept_v4", func(program *ebpf.Program) (link.Link, error) {
				return link.AttachTracing(link.TracingOptions{Program: program})
			})
		case networkBackendKretprobe:
			err = attach("kretprobe/inet_csk_accept", "handle_inet_csk_accept_kretprobe", func(program *ebpf.Program) (link.Link, error) {
				return link.Kretprobe("inet_csk_accept", program, nil)
			})
		default:
			err = fmt.Errorf("network backend is not selected")
		}
		if err != nil {
			return nil, err
		}
	}
	if modules.enabled(moduleProc) || modules.enabled(moduleFile) || modules.enabled(moduleOps) {
		if err := attach("tracepoint/raw_syscalls/sys_enter", "handle_sys_enter", func(program *ebpf.Program) (link.Link, error) {
			return link.Tracepoint("raw_syscalls", "sys_enter", program, nil)
		}); err != nil {
			return nil, err
		}
		if err := attach("tracepoint/raw_syscalls/sys_exit", "handle_sys_exit", func(program *ebpf.Program) (link.Link, error) {
			return link.Tracepoint("raw_syscalls", "sys_exit", program, nil)
		}); err != nil {
			return nil, err
		}
	}
	if modules.enabled(moduleFile) {
		if profile.fileBackend == fileBackendTracing {
			tracingPrograms := []struct{ hook, program string }{
				{"fexit/do_filp_open", "handle_do_filp_open"},
				{"fentry/filp_close", "handle_filp_close"},
				{"fentry/security_file_open", "handle_security_file_open"},
				{"fentry/security_file_permission", "handle_security_file_permission"},
				{"fentry/rw_verify_area", "handle_rw_verify_area"},
				{"fentry/vfs_read", "handle_vfs_read_enter"}, {"fexit/vfs_read", "handle_vfs_read_exit"},
				{"fentry/vfs_write", "handle_vfs_write_enter"}, {"fexit/vfs_write", "handle_vfs_write_exit"},
				{"fentry/vfs_iter_read", "handle_vfs_iter_read_enter"}, {"fexit/vfs_iter_read", "handle_vfs_iter_read_exit"},
				{"fentry/vfs_iter_write", "handle_vfs_iter_write_enter"}, {"fexit/vfs_iter_write", "handle_vfs_iter_write_exit"},
				{"fentry/vfs_readv", "handle_vfs_readv_enter"}, {"fexit/vfs_readv", "handle_vfs_readv_exit"},
				{"fentry/vfs_writev", "handle_vfs_writev_enter"}, {"fexit/vfs_writev", "handle_vfs_writev_exit"},
			}
			for _, item := range tracingPrograms {
				if err := attach(item.hook, item.program, func(program *ebpf.Program) (link.Link, error) {
					return link.AttachTracing(link.TracingOptions{Program: program})
				}); err != nil {
					return nil, err
				}
			}
		} else if profile.fileBackend == fileBackendKprobe {
			kprobePrograms := []struct {
				hook, symbol, program string
				ret                   bool
			}{
				{"kretprobe/do_filp_open", "do_filp_open", "handle_do_filp_open_kretprobe", true},
				{"kprobe/filp_close", "filp_close", "handle_filp_close_kprobe", false},
				{"kprobe/rw_verify_area", "rw_verify_area", "handle_rw_verify_area_kprobe", false},
				{"kprobe/vfs_read", "vfs_read", "handle_vfs_read_enter_kprobe", false},
				{"kretprobe/vfs_read", "vfs_read", "handle_vfs_read_exit_kretprobe", true},
				{"kprobe/vfs_write", "vfs_write", "handle_vfs_write_enter_kprobe", false},
				{"kretprobe/vfs_write", "vfs_write", "handle_vfs_write_exit_kretprobe", true},
				{"kprobe/vfs_iter_read", "vfs_iter_read", "handle_vfs_iter_read_enter_kprobe", false},
				{"kretprobe/vfs_iter_read", "vfs_iter_read", "handle_vfs_iter_read_exit_kretprobe", true},
				{"kprobe/vfs_iter_write", "vfs_iter_write", "handle_vfs_iter_write_enter_kprobe", false},
				{"kretprobe/vfs_iter_write", "vfs_iter_write", "handle_vfs_iter_write_exit_kretprobe", true},
				{"kprobe/vfs_readv", "vfs_readv", "handle_vfs_readv_enter_kprobe", false},
				{"kretprobe/vfs_readv", "vfs_readv", "handle_vfs_readv_exit_kretprobe", true},
				{"kprobe/vfs_writev", "vfs_writev", "handle_vfs_writev_enter_kprobe", false},
				{"kretprobe/vfs_writev", "vfs_writev", "handle_vfs_writev_exit_kretprobe", true},
			}
			for _, item := range kprobePrograms {
				operation := func(program *ebpf.Program) (link.Link, error) {
					return link.Kprobe(item.symbol, program, nil)
				}
				if item.ret {
					operation = func(program *ebpf.Program) (link.Link, error) {
						return link.Kretprobe(item.symbol, program, nil)
					}
				}
				if err := attach(item.hook, item.program, operation); err != nil {
					return nil, err
				}
			}
		} else {
			return nil, fmt.Errorf("file backend is not selected")
		}
	}
	return links, nil
}

// moduleAttachmentSummary presents public modules separately from hidden PID-scope hooks.
func moduleAttachmentSummary(modules moduleSet, pidScopeEnabled bool) string {
	parts := make([]string, 0, 5)
	for _, definition := range moduleRegistry {
		value := "disabled"
		if modules.enabled(definition.flag) {
			value = definition.events
		}
		parts = append(parts, definition.name+"="+value)
	}
	if !modules.enabled(moduleProc) && pidScopeEnabled {
		parts = append(parts, "internal_hooks=pid_scope_fork,pid_scope_exit")
	}
	return strings.Join(parts, " ")
}

// closeLinks releases successfully attached programs in reverse order.
func closeLinks(links []link.Link) {
	for index := len(links) - 1; index >= 0; index-- {
		_ = links[index].Close()
	}
}

// logStats reports kernel health counters through node_exporter's logger without contaminating JSONL stdout.
func logStats(logger *log.Logger, statsMap *ebpf.Map) {
	possibleCPUs, err := ebpf.PossibleCPU()
	if err != nil {
		logger.Printf("security_audit stats unavailable: %v", err)
		return
	}
	values := make([]uint64, len(statNames))
	for index := range statNames {
		perCPU := make([]uint64, possibleCPUs)
		key := uint32(index)
		if err := statsMap.Lookup(key, &perCPU); err != nil {
			logger.Printf("security_audit stats unavailable: counter=%s error=%v", statNames[index], err)
			return
		}
		for _, value := range perCPU {
			values[index] += value
		}
	}
	logger.Printf("security_audit stats: process_emitted=%d inet_csk_accept_emitted=%d file_open_emitted=%d file_read_emitted=%d file_write_emitted=%d file_close_emitted=%d unlink_emitted=%d signal_send_emitted=%d exec_argv_truncated=%d filtered=%d ringbuf_dropped=%d",
		values[0], values[1], values[2], values[3], values[4], values[5], values[6], values[7], values[8], values[9], values[10])
}
