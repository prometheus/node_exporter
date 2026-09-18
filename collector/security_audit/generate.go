package securityaudit

// bpf2go compiles architecture-specific CO-RE objects. Unlike the original collector, this
// compatibility build contains kprobes whose PT_REGS argument layout differs between amd64 and
// arm64, so sharing one generic bpfel object would read the wrong registers on one architecture.
//go:generate go run github.com/cilium/ebpf/cmd/bpf2go -target amd64,arm64 -tags linux -type process_event -type exec_event -type network_event -type file_event -type signal_event -type process_context -type runtime_config bpf audit.c -- -I./include
