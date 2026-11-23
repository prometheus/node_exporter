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
	"ssh_command_emitted", "ssh_command_bytes", "ssh_command_truncated", "ssh_read_failed",
	"ssh_parse_read_failed", "ssh_parse_limit", "ssh_parse_unsupported",
	"file_io_aggregated", "file_aggregate_dropped", "file_aggregate_deferred",
}

type inspectedKernel struct {
	release string
	arch    string
	types   *btf.Spec
	inetABI inetCSKAcceptABI
}

type auditActivation struct {
	modules          moduleSet
	loaded           *loadedAuditObjects
	links            []link.Link
	resolved         []processSnapshot
	profile          compatibilityProfile
	preferredProfile compatibilityProfile
	activationErrors []string
	sshTracker       *sshSessionTracker
	sshProbes        *sshProbeManager
}

// activateAudit loads, configures, and attaches one exact module set as an all-or-nothing attempt.
func activateAudit(ctx context.Context, kernel inspectedKernel, cfg runtimeConfig,
	modules moduleSet, logger *log.Logger) (*auditActivation, error) {
	preferred := selectCompatibility(kernel, modules)
	var sshBtrfs sshBtrfsLayout
	if modules.enabled(moduleSSH) {
		var err error
		sshBtrfs, err = inspectSSHBtrfsLayout(kernel.types, btf.LoadKernelModuleSpec)
		if err != nil {
			logger.Printf("security_audit SSH Btrfs shell identity unavailable: %v", err)
		}
	}
	var activationErrors []string
	aggregateInterval := time.Duration(0)
	if cfg.fileRWMode == "aggregate" {
		aggregateInterval = cfg.fileRWAggregateInterval
	}
	for _, candidate := range backendCandidates(preferred, modules) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		loaded, loadErr := loadSelectedBPFObjects(modules, len(cfg.pids) > 0, candidate,
			ebpf.CollectionOptions{Programs: ebpf.ProgramOptions{KernelTypes: kernel.types}}, sshBtrfs, cfg.ringbufSize, aggregateInterval)
		if loadErr != nil {
			activationErrors = append(activationErrors, fmt.Sprintf("load(file=%s,network=%s): %s",
				candidate.fileBackend, candidate.networkBackend, compactErrorText(loadErr.Error())))
			continue
		}
		resolved, configureErr := configureProcessScope(loaded.objects, cfg.pids, modules)
		if configureErr != nil {
			loaded.Close()
			return nil, configureErr
		}
		links, attachErr := attachAuditPrograms(loaded, modules, len(cfg.pids) > 0, candidate)
		if attachErr != nil {
			loaded.Close()
			activationErrors = append(activationErrors, fmt.Sprintf("attach(file=%s,network=%s): %s",
				candidate.fileBackend, candidate.networkBackend, compactErrorText(attachErr.Error())))
			continue
		}
		// Refresh after fork hooks are attached so activation cannot miss newly created processes.
		resolved, configureErr = configureProcessScope(loaded.objects, cfg.pids, modules)
		if configureErr != nil {
			closeLinks(links)
			loaded.Close()
			return nil, configureErr
		}
		var tracker *sshSessionTracker
		var probes *sshProbeManager
		if modules.enabled(moduleSSH) {
			logger.Printf("security_audit SSH Bash loop: program=%s", loaded.bashReturnProgram)
			probes = newSSHProbeManager(loaded, "/proc", logger)
			probes.profiles = cfg.sshProfiles
			probes.resolver = cfg.sshResolver
			if probeErr := probes.reconcile(); probeErr != nil {
				probes.Close()
				closeLinks(links)
				loaded.Close()
				activationErrors = append(activationErrors, "ssh_probe_init: "+probeErr.Error())
				continue
			}
			tracker = newSSHSessionTracker(loaded.objects.SshSessions, "/proc", cfg.pids)
			if trackerErr := tracker.reconcile(); trackerErr != nil {
				probes.Close()
				closeLinks(links)
				loaded.Close()
				activationErrors = append(activationErrors, "ssh_session_init: "+compactErrorText(trackerErr.Error()))
				continue
			}
		}
		return &auditActivation{
			modules: modules, loaded: loaded, links: links, resolved: resolved, profile: candidate,
			preferredProfile: preferred, activationErrors: activationErrors, sshTracker: tracker, sshProbes: probes,
		}, nil
	}
	return nil, fmt.Errorf("unsupported_capability release=%s arch=%s candidates_exhausted=true errors=%q",
		kernel.release, kernel.arch, compactErrorText(strings.Join(activationErrors, "; ")))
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
	cfg.sshProfiles, err = loadSSHProfiles(sshProfilesFile, cfg.modules, logger)
	if err != nil {
		logger.Printf("security_audit SSH offline profiles unavailable: %v", err)
	}
	if cfg.modules.enabled(moduleSSH) {
		cfg.sshResolver = newSSHProfileResolver(cfg.output, cfg.sshProfiles, logger)
		if err != nil {
			cfg.sshResolver.offlineError = err.Error()
		}
		if reportErr := cfg.sshResolver.writeReport(); reportErr != nil {
			logger.Printf("security_audit SSH autocheck report failed: %v", reportErr)
		}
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
	requestedModules := cfg.modules
	activeModules := requestedModules
	if requestedModules.enabled(moduleSSH) {
		if capabilityErr := checkSSHCapabilities(); capabilityErr != nil {
			activeModules &^= moduleSSH
			logger.Printf("security_audit module enable failed: module=ssh status=disabled release=%s reason=%q continuing_modules=%s",
				kernel.release, compactErrorText(capabilityErr.Error()), strings.Join(activeModules.names(), ","))
		} else {
			logger.Printf("security_audit module preflight passed: module=ssh release=%s minimum=5.10 hooks=uprobe,uretprobe,sched_process_fork,sched_process_exec,sched_process_exit",
				kernel.release)
		}
	}
	if activeModules == 0 {
		return fmt.Errorf("no active eBPF modules: requested=%s", strings.Join(requestedModules.names(), ","))
	}

	activation, activationErr := activateAudit(ctx, kernel, cfg, activeModules, logger)
	if activationErr != nil && activeModules.enabled(moduleSSH) && activeModules != moduleSSH {
		fallbackModules := activeModules &^ moduleSSH
		logger.Printf("security_audit module enable failed: module=ssh status=disabled release=%s reason=%q continuing_modules=%s",
			kernel.release, compactErrorText(activationErr.Error()), strings.Join(fallbackModules.names(), ","))
		activation, activationErr = activateAudit(ctx, kernel, cfg, fallbackModules, logger)
	}
	if activationErr != nil {
		if activeModules == moduleSSH {
			logger.Printf("security_audit module enable failed: module=ssh status=disabled release=%s reason=%q continuing_modules=none",
				kernel.release, compactErrorText(activationErr.Error()))
		}
		return activationErr
	}
	cfg.modules = activation.modules
	loaded := activation.loaded
	links := activation.links
	resolved := activation.resolved
	profile := activation.profile
	preferredProfile := activation.preferredProfile
	defer loaded.Close()
	defer closeLinks(links)
	if activation.sshProbes != nil {
		defer activation.sshProbes.Close()
	}
	objects := loaded.objects
	btfFunctions := cfg.modules.btfFunctionNames(preferredProfile)
	btfFunctionText := "none"
	if len(btfFunctions) > 0 {
		btfFunctionText = strings.Join(btfFunctions, ",")
	}
	logger.Printf("security_audit kernel check passed: release=%s arch=%s minimum=5.10 btf=true trampoline=%t requested_modules=%s active_modules=%s btf_functions=%s",
		kernel.release, kernel.arch, preferredProfile.trampolineAvailable,
		strings.Join(requestedModules.names(), ","), strings.Join(cfg.modules.names(), ","), btfFunctionText)
	if preferredProfile.trampolineError != "" {
		logger.Printf("security_audit capability fallback: trampoline=false reason=%q file_backend=%s network_backend=%s",
			compactErrorText(preferredProfile.trampolineError), preferredProfile.fileBackend,
			preferredProfile.networkBackend)
	}
	if profile.fileBackend != preferredProfile.fileBackend || profile.networkBackend != preferredProfile.networkBackend {
		logger.Printf("security_audit capability fallback selected: preferred_file_backend=%s preferred_network_backend=%s file_backend=%s network_backend=%s prior_errors=%q",
			preferredProfile.fileBackend, preferredProfile.networkBackend,
			profile.fileBackend, profile.networkBackend,
			compactErrorText(strings.Join(activation.activationErrors, "; ")))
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
	logger.Printf("security_audit attached: %s file_backend=%s network_backend=%s file_rw_mode=%s file_rw_aggregate_interval=%s ringbuf_size_bytes=%d",
		moduleAttachmentSummary(cfg.modules, len(cfg.pids) > 0), profile.fileBackend,
		profile.networkBackend, cfg.fileRWMode,
		aggregateIntervalText(cfg.fileRWAggregateInterval), objects.Events.MaxEntries())

	reader, err := ringbuf.NewReader(objects.Events)
	if err != nil {
		return fmt.Errorf("open events RingBuffer: %w", err)
	}
	defer reader.Close()
	var kernelAggregates *fileAggregateFlusher
	if cfg.modules.enabled(moduleFile) && cfg.fileRWMode == "aggregate" {
		kernelAggregates = newFileAggregateFlusher(loaded, cfg.fileRWAggregateInterval, cfg.ringbufSize)
	}
	draining := false
	var sshCommands *sshCommandProcessor
	var sshTracker = activation.sshTracker
	readPollInterval := 500 * time.Millisecond
	if cfg.modules.enabled(moduleSSH) {
		eventClock, clockErr := sshEventClock()
		if clockErr != nil {
			return fmt.Errorf("SSH event clock: %w", clockErr)
		}
		sshCommands = newSSHCommandProcessor(eventClock, sshTracker.enrich)
	}

	var ticker *time.Ticker
	var statsChannel <-chan time.Time
	if cfg.statsInterval > 0 {
		ticker = time.NewTicker(cfg.statsInterval)
		defer ticker.Stop()
		statsChannel = ticker.C
	}
	var sshReconcileTicker *time.Ticker
	var sshReconcileChannel <-chan time.Time
	if sshTracker != nil {
		sshReconcileTicker = time.NewTicker(5 * time.Second)
		defer sshReconcileTicker.Stop()
		sshReconcileChannel = sshReconcileTicker.C
	}
	var sshRefreshDue time.Time
	ready <- nil
	readySent = true
	if stopRetention := startOutputRetention(ctx, output, cfg.outputRetentionDays, logger); stopRetention != nil {
		defer stopRetention()
	}

	for {
		select {
		case <-ctx.Done():
			if kernelAggregates != nil && !draining {
				closeLinks(links)
				kernelAggregates.beginDrain()
				draining = true
			}
			if kernelAggregates == nil {
				if sshCommands != nil {
					if err := writeSSHCommandRecords(output, sshCommands.flushExpired(time.Now(), true)); err != nil {
						return err
					}
				}
				logStats(logger, objects.Stats)
				return nil
			}
		case <-statsChannel:
			logStats(logger, objects.Stats)
		case <-sshReconcileChannel:
			if err := sshTracker.reconcile(); err != nil {
				logger.Printf("security_audit SSH session refresh failed: %v", err)
			}
			if err := activation.sshProbes.reconcile(); err != nil {
				logger.Printf("security_audit SSH probe refresh failed: %v", err)
			}
			logger.Printf("security_audit SSH command health: incomplete=%d unconfirmed_remote_discarded=%d parse_snapshots_discarded=%d parse_transport_loss=%d parse_render_failed=%d",
				sshCommands.incompleteCount, sshCommands.discardedRemote, sshCommands.discardedParse, sshCommands.parseTransportLoss, sshCommands.parseRenderFailure)
		default:
		}

		now := time.Now()
		if kernelAggregates != nil {
			if err := kernelAggregates.step(now); err != nil {
				return err
			}
			if draining && kernelAggregates.drained() {
				if sshCommands != nil {
					if err := writeSSHCommandRecords(output, sshCommands.flushExpired(now, true)); err != nil {
						return err
					}
				}
				logStats(logger, objects.Stats)
				return nil
			}
		}
		if sshCommands != nil {
			if err := writeSSHCommandRecords(output, sshCommands.flushExpired(now, false)); err != nil {
				return err
			}
		}
		if sshTracker != nil && !sshRefreshDue.IsZero() && !sshRefreshDue.After(now) {
			if err := sshTracker.reconcile(); err != nil {
				logger.Printf("security_audit SSH session refresh failed: %v", err)
			}
			if err := activation.sshProbes.reconcile(); err != nil {
				logger.Printf("security_audit SSH probe refresh failed: %v", err)
			}
			sshRefreshDue = time.Time{}
		}
		reader.SetDeadline(now.Add(readPollInterval))
		record, err := reader.Read()
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				if sshCommands != nil {
					if err := writeSSHCommandRecords(output,
						sshCommands.flushExpired(time.Now(), false)); err != nil {
						return err
					}
				}
				continue
			}
			if errors.Is(err, ringbuf.ErrClosed) {
				if sshCommands != nil {
					if flushErr := writeSSHCommandRecords(output, sshCommands.flushExpired(time.Now(), true)); flushErr != nil {
						return flushErr
					}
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
		if _, ok := decoded.(aggregateFileRecord); ok && kernelAggregates != nil {
			kernelAggregates.acknowledge()
		}
		switch sshRecord := decoded.(type) {
		case sshControlRecord:
			if sshTracker == nil {
				continue
			}
			if sshRecord.eventType == eventSSHSessionExit {
				if err := writeSSHCommandRecords(output, sshCommands.remove(sshRecord.subjectPID)); err != nil {
					return err
				}
				sshTracker.remove(sshRecord.subjectPID)
			} else if sshRefreshDue.IsZero() {
				sshRefreshDue = time.Now().Add(50 * time.Millisecond)
			}
			continue
		case sshCommandChunk:
			if sshCommands != nil {
				if err := writeSSHCommandRecords(output, sshCommands.add(sshRecord)); err != nil {
					return err
				}
			}
			continue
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
	if modules.enabled(moduleSSH) {
		sshPrograms := []struct {
			hook      string
			program   string
			operation func(*ebpf.Program) (link.Link, error)
		}{
			{"raw_tracepoint/sched_process_fork", "handle_ssh_process_fork", func(program *ebpf.Program) (link.Link, error) {
				return link.AttachRawTracepoint(link.RawTracepointOptions{Name: "sched_process_fork", Program: program})
			}},
			{"tracepoint/sched/sched_process_exit", "handle_ssh_process_exit", func(program *ebpf.Program) (link.Link, error) {
				return link.Tracepoint("sched", "sched_process_exit", program, nil)
			}},
			{"tracepoint/sched/sched_process_exec", "handle_ssh_process_exec", func(program *ebpf.Program) (link.Link, error) {
				return link.Tracepoint("sched", "sched_process_exec", program, nil)
			}},
		}
		for _, item := range sshPrograms {
			if err := attach(item.hook, item.program, item.operation); err != nil {
				return nil, err
			}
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

// writeSSHCommandRecords writes complete or explicitly incomplete command records as JSONL.
func writeSSHCommandRecords(output io.Writer, records []*sshCommandRecord) error {
	for _, record := range records {
		if record == nil {
			continue
		}
		if err := writeRecord(output, record); err != nil {
			return fmt.Errorf("write SSH command event: %w", err)
		}
	}
	return nil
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
	parts := make([]string, len(statNames))
	for index, name := range statNames {
		parts[index] = fmt.Sprintf("%s=%d", name, values[index])
	}
	logger.Printf("security_audit stats: %s", strings.Join(parts, " "))
}
