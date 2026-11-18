package securityaudit

// bpf2go compiles architecture-specific CO-RE objects. Unlike the original collector, this
// compatibility build contains kprobes whose PT_REGS argument layout differs between amd64 and
// arm64, so sharing one generic bpfel object would read the wrong registers on one architecture.
//go:generate go run github.com/cilium/ebpf/cmd/bpf2go -target amd64,arm64 -tags linux -type process_event -type exec_event -type network_event -type file_event -type signal_event -type ssh_control_event -type ssh_command_event -type ssh_binary_key -type ssh_session -type process_context -type runtime_config -type file_aggregate_key -type file_aggregate_event -type file_aggregate_control -type file_aggregate_request bpf audit.c -- -I./include
