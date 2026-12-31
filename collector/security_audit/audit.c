//go:build ignore

#include "vmlinux.h"
#include "bpf_helpers.h"
#include "bpf_core_read.h"

// The repository's portable vmlinux.h was generated on x86 and therefore doesn't declare the
// arm64 userspace register view expected by bpf_tracing.h. Kprobe context registers are a fixed
// architecture ABI rather than a CO-RE kernel type, so provide that view only for the arm64 BPF
// compilation. Keep this layout aligned with arch/arm64/include/uapi/asm/ptrace.h.
#if defined(__TARGET_ARCH_arm64)
struct user_pt_regs {
    unsigned long regs[31];
    unsigned long sp;
    unsigned long pc;
    unsigned long pstate;
};
#endif

#include "bpf_tracing.h"
#include "bpf_endian.h"

#define TASK_COMM_LEN 16
#define EXECUTABLE_LEN 256
#define REQUEST_PATH_LEN 256
#define PATH_LEN 512
#define MAX_ARGC 64
#define MAX_ARG_LEN 8192
#define MAX_ARGV_BYTES 16384
#define AF_INET_VALUE 2
#define AF_INET6_VALUE 10
#define IPPROTO_TCP_VALUE 6
#define AT_REMOVEDIR_VALUE 0x200
#define MAX_ERRNO_VALUE 4095
// Commands are copied in bounded chunks; each logical input is capped at 64 KiB.
#define SSH_CHUNK_BYTES 4096
#define SSH_COMMAND_BYTES 65536
#define SSH_CHUNK_LAST 1
#define SSH_CHUNK_TRUNCATED 2
#define SSH_CHUNK_READ_FAILED 4

struct proto_accept_arg;

enum audit_event_type {
    EVENT_PROCESS_FORK = 1,
    EVENT_PROCESS_EXEC = 2,
    EVENT_PROCESS_EXIT = 3,
    EVENT_INET_CSK_ACCEPT = 4,
    EVENT_FILE_OPEN = 5,
    EVENT_FILE_READ = 6,
    EVENT_FILE_WRITE = 7,
    EVENT_FILE_CLOSE = 8,
    EVENT_FILE_UNLINK = 9,
    EVENT_DIRECTORY_REMOVE = 10,
    EVENT_SIGNAL_SEND = 11,
    EVENT_SSH_SESSION_REFRESH = 12,
    EVENT_SSH_COMMAND = 13,
    EVENT_SSH_SESSION_EXIT = 14,
    EVENT_SSH_EXEC = 16,
    EVENT_FILE_READ_AGGREGATE = 17,
    EVENT_FILE_WRITE_AGGREGATE = 18,

};

enum audit_stat_index {
    STAT_PROCESS_EMITTED = 0,
    STAT_INET_CSK_ACCEPT_EMITTED = 1,
    STAT_FILE_OPEN_EMITTED = 2,
    STAT_FILE_READ_EMITTED = 3,
    STAT_FILE_WRITE_EMITTED = 4,
    STAT_FILE_CLOSE_EMITTED = 5,
    STAT_UNLINK_EMITTED = 6,
    STAT_SIGNAL_SEND_EMITTED = 7,
    STAT_EXEC_ARGV_TRUNCATED = 8,
    STAT_FILTERED = 9,
    STAT_RINGBUF_DROPPED = 10,
    STAT_SSH_COMMAND_EMITTED = 11,
    STAT_SSH_COMMAND_BYTES = 12,
    STAT_SSH_COMMAND_TRUNCATED = 13,
    STAT_SSH_READ_FAILED = 14,
    STAT_SSH_PARSE_READ_FAILED = 15,
    STAT_SSH_PARSE_LIMIT = 16,
    STAT_SSH_PARSE_UNSUPPORTED = 17,
    STAT_FILE_IO_AGGREGATED = 18,
    STAT_FILE_AGGREGATE_DROPPED = 19,
    STAT_FILE_AGGREGATE_DEFERRED = 20,
    STAT_MAX = 21,
};

// audit_module_flag is the kernel half of Go's moduleSet interface. These values are persisted in
// runtime_config, so keep both definitions aligned when adding a module.
enum audit_module_flag {
    MODULE_PROC = 1U << 0,
    MODULE_FILE = 1U << 1,
    MODULE_NETWORK = 1U << 2,
    MODULE_OPS = 1U << 3,
    MODULE_SSH = 1U << 4, // 与 Go 的 moduleSSH 位值一致，独立控制 SSH 探针。
};

enum syscall_slot {
    SYSCALL_EXECVE = 0,
    SYSCALL_EXECVEAT = 1,
    SYSCALL_OPENAT = 2,
    SYSCALL_OPENAT2 = 3,
    SYSCALL_CLOSE = 4,
    SYSCALL_UNLINK = 5,
    SYSCALL_UNLINKAT = 6,
    SYSCALL_RMDIR = 7,
    SYSCALL_KILL = 8,
    SYSCALL_TKILL = 9,
    SYSCALL_TGKILL = 10,
    SYSCALL_PIDFD_SEND_SIGNAL = 11,
    SYSCALL_SLOT_MAX = 12,
};

enum syscall_kind {
    AUDIT_SYSCALL_NONE = 0,
    AUDIT_SYSCALL_EXECVE = 1,
    AUDIT_SYSCALL_EXECVEAT = 2,
    AUDIT_SYSCALL_OPENAT = 3,
    AUDIT_SYSCALL_OPENAT2 = 4,
    AUDIT_SYSCALL_CLOSE = 5,
    AUDIT_SYSCALL_UNLINK = 6,
    AUDIT_SYSCALL_UNLINKAT = 7,
    AUDIT_SYSCALL_RMDIR = 8,
    AUDIT_SYSCALL_KILL = 9,
    AUDIT_SYSCALL_TKILL = 10,
    AUDIT_SYSCALL_TGKILL = 11,
    AUDIT_SYSCALL_PIDFD_SEND_SIGNAL = 12,
};

enum pending_kind {
    PENDING_OPEN = 1,
    PENDING_CLOSE = 2,
    PENDING_UNLINK = 3,
    PENDING_SIGNAL = 4,
};

enum signal_target_kind {
    SIGNAL_TARGET_PROCESS = 1,
    SIGNAL_TARGET_THREAD = 2,
    SIGNAL_TARGET_THREAD_GROUP = 3,
    SIGNAL_TARGET_CURRENT_GROUP = 4,
    SIGNAL_TARGET_PROCESS_GROUP = 5,
    SIGNAL_TARGET_ALL = 6,
    SIGNAL_TARGET_PIDFD = 7,
};

struct runtime_config {
    __u32 pid_filter_enabled;
    __u32 enabled_modules;
    __s32 syscall_ids[SYSCALL_SLOT_MAX];
};

struct process_context {
    __u64 start_time_ns;
    __u32 ppid;
    __u32 uid;
    __u32 gid;
    char comm[TASK_COMM_LEN];
    char executable[EXECUTABLE_LEN];
};

struct audit_event_header {
    __u64 timestamp_ns;
    __u32 event_type;
    __u32 pid;
    __u32 tid;
    __u32 uid;
    __u32 gid;
    char comm[TASK_COMM_LEN];
    __u32 padding;
};

struct process_event {
    struct audit_event_header header;
    __u64 duration_ns;
    __u32 ppid;
    __u32 exit_code;
    __u32 signal;
    __u8 has_exit_code;
    __u8 core_dumped;
    __u8 reserved[2];
    char executable[EXECUTABLE_LEN];
};

struct exec_event {
    struct audit_event_header header;
    __u32 ppid;
    __u16 argc;
    __u8 argv_truncated;
    __u8 reserved;
    char executable[EXECUTABLE_LEN];
    char argv[MAX_ARGV_BYTES];
};

struct network_event {
    struct audit_event_header header;
    __u16 family;
    __u16 local_port;
    __u16 remote_port;
    __u16 reserved;
    __u8 local_addr[16];
    __u8 remote_addr[16];
};

struct file_event {
    struct audit_event_header header;
    __u64 requested_bytes;
    __u64 bytes;
    __u64 device;
    __u64 inode;
    __u64 flags;
    __u64 mode;
    __u64 resolve;
    __s64 dirfd;
    __s64 result;
    __u32 fd;
    __u32 syscall_kind;
    __s32 error_number;
    __u32 path_offset;
    __u8 success;
    __u8 path_resolved;
    __u8 reserved[6];
    char requested_path[REQUEST_PATH_LEN];
    char path[PATH_LEN];
};

// Aggregate keys preserve the existing PID/file/direction/window semantics.
struct file_aggregate_key {
    __u64 window_start_ns, device, inode;
    __u32 pid, event_type;
};

struct file_aggregate_event {
    struct audit_event_header header;
    __u64 window_start_ns, window_end_ns;
    __u64 device, inode, operations, bytes;
    __u32 path_offset;
    __u8 path_resolved;
    __u8 reserved[3];
    char path[PATH_LEN];
};

struct file_aggregate_value {
    __u64 writers;
    struct file_aggregate_event event;
};

struct file_aggregate_control {
    __u64 min_window_ns;
    __u64 last_request_id;
    __u32 last_result;
    __u32 reserved;
};

struct file_aggregate_request {
    struct file_aggregate_key key;
    __u64 request_id;
};

const struct file_aggregate_request *unused_file_aggregate_request __attribute__((unused));
const volatile __u64 file_aggregate_interval_ns = 0;
const volatile __u64 file_aggregate_wall_offset_ns = 0;

struct signal_event {
    struct audit_event_header header;
    __s64 target;
    __s64 result;
    __s32 error_number;
    __u32 syscall_kind;
    __s32 target_tgid;
    __s32 target_tid;
    __u32 signal;
    __u32 target_kind;
    __u8 success;
    __u8 reserved[7];
};

// Process lifecycle notifications let userspace refresh and clean SSH metadata.
struct ssh_control_event {
    struct audit_event_header header;
    __u32 subject_pid; // 新建或退出的 sshd 子进程 PID。
    __u32 parent_pid;  // 对应的上层 sshd 进程 PID。
};

// The only userspace ABI read directly is Linux LP64 struct passwd (name and uid).
// No OpenSSH-private struct offsets are embedded in the collector.
struct ssh_session {
    __u64 start_ticks;
    __u64 session_start_ticks;
    __u64 socket_inode;
    __u64 netns;
    __u32 sshd_pid;
    __s32 socket_fd;
    __u32 session_pid;
    __u32 login_uid;
    __u32 remote_port;
    __u32 have_user;
    char username[64];
    char remote_ip[48];
};

struct ssh_command_event {
    struct audit_event_header header;
    struct ssh_session session;
    __u64 command_id;
    __u32 source;
    __u32 chunk_index;
    __u32 captured_bytes;
    __u32 flags;
    char data[SSH_CHUNK_BYTES];
};

struct ssh_binary_key {
    __u64 device;
    __u64 inode;
};

// Offsets supplied from kernel or module BTF; zero enabled means Btrfs identity is unavailable.
struct ssh_btrfs_layout {
    __u32 enabled;
    __u32 vfs_inode_offset;
    __u32 root_offset;
    __u32 anon_dev_offset;
};

const volatile struct ssh_btrfs_layout ssh_btrfs_offsets = {};
#define SSH_BTRFS_SUPER_MAGIC 0x9123683EUL

struct ssh_parser_profile {
    __u64 entry, caller, interactive, sourcelevel, result;
    __u32 source, reserved;
};

struct ssh_input_call {
    __u64 caller, result;
    __u32 source;
    __u32 reserved;
};

struct exec_pending {
    __u16 argc;
    __u8 argv_truncated;
    __u8 reserved;
    __u32 argv_bytes;
    char argv[MAX_ARGV_BYTES];
    // Verifier-only safety margin; this is never copied into an event or counted as argv data.
    // For bpf_probe_read_user_str(argv + offset, read_size), the verifier combines the independent
    // maxima offset=MAX_ARGV_BYTES-1 and read_size=MAX_ARG_LEN. It does not retain the relationship
    // read_size <= MAX_ARGV_BYTES-offset, so without tail padding it rejects the helper call as a
    // possible out-of-bounds map write. Keep this padding when changing either argv bound.
    char verifier_padding[MAX_ARG_LEN];
};

struct syscall_pending {
    __u32 kind;
    __u32 syscall_kind;
    __s64 dirfd;
    __u64 flags;
    __u64 mode;
    __u64 resolve;
    __s64 target;
    __s32 target_tgid;
    __s32 target_tid;
    __u32 signal;
    __u32 target_kind;
    __u32 fd;
    __u32 path_offset;
    __u64 device;
    __u64 inode;
    __u8 path_resolved;
    __u8 directory_remove;
    __u8 reserved[6];
    char requested_path[REQUEST_PATH_LEN];
    char path[PATH_LEN];
};

struct io_pending {
    __u64 requested_bytes;
    __u64 device;
    __u64 inode;
    __u32 path_offset;
    __u8 path_resolved;
    __u8 reserved[3];
    char path[PATH_LEN];
};

const struct process_event *unused_process_event __attribute__((unused));
const struct exec_event *unused_exec_event __attribute__((unused));
const struct network_event *unused_network_event __attribute__((unused));
const struct file_event *unused_file_event __attribute__((unused));
const struct signal_event *unused_signal_event __attribute__((unused));
const struct ssh_control_event *unused_ssh_control_event __attribute__((unused));
const struct ssh_command_event *unused_ssh_command_event __attribute__((unused));
const struct ssh_session *unused_ssh_session __attribute__((unused));
const struct process_context *unused_process_context __attribute__((unused));
const struct runtime_config *unused_runtime_config __attribute__((unused));
const struct exec_pending empty_exec_pending = {};

struct {
    __uint(type, BPF_MAP_TYPE_RINGBUF);
    __uint(max_entries, 1 << 24);
} events SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, 65536);
    __type(key, __u32);
    __type(value, struct process_context);
} process_contexts SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, 65536);
    __type(key, __u32);
    __type(value, __u8);
} allowed_pids SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct runtime_config);
} config_map SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, STAT_MAX);
    __type(key, __u32);
    __type(value, __u64);
} stats SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 1024);
    __type(key, __u64);
    __type(value, struct exec_pending);
} pending_execs SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 16384);
    __type(key, __u64);
    __type(value, struct syscall_pending);
} pending_syscalls SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 16384);
    __type(key, __u64);
    __type(value, struct io_pending);
} pending_reads SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 16384);
    __type(key, __u64);
    __type(value, struct io_pending);
} pending_writes SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct syscall_pending);
} syscall_scratch SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct io_pending);
} io_scratch SEC(".maps");

// Every SSH descendant has a generation-checked identity, independent of proc/network modules.
struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, 16384);
    __type(key, __u32);
    __type(value, struct ssh_session);
} ssh_sessions SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, 1024);
    __type(key, struct ssh_binary_key);
    __type(value, struct ssh_parser_profile);
} ssh_shells SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_LRU_HASH);
    __uint(max_entries, 16384);
    __type(key, __u64);
    __type(value, struct ssh_input_call);
} ssh_input_calls SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct ssh_command_event);
} ssh_command_scratch SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, 16384);
    __type(key, struct file_aggregate_key);
    __type(value, struct file_aggregate_value);
} file_aggregates SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct file_aggregate_control);
} file_aggregate_control_map SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct file_aggregate_value);
} file_aggregate_scratch SEC(".maps");

char __license[] SEC("license") = "Dual MIT/GPL";

// increment_stat records collector health without blocking the observed process.
static __always_inline void increment_stat(__u32 index)
{
    __u64 *value = bpf_map_lookup_elem(&stats, &index);
    if (value)
        __sync_fetch_and_add(value, 1);
}

// increment_stat_by records byte counters while keeping the hot path lock-free per CPU.
static __always_inline void increment_stat_by(__u32 index, __u64 amount)
{
    __u64 *value = bpf_map_lookup_elem(&stats, &index);
    if (value)
        __sync_fetch_and_add(value, amount);
}

// runtime_configuration returns the single userspace-populated runtime configuration.
static __always_inline struct runtime_config *runtime_configuration(void)
{
    __u32 key = 0;
    return bpf_map_lookup_elem(&config_map, &key);
}

// pid_filter_enabled returns whether the userspace PID allowlist is active.
static __always_inline bool pid_filter_enabled(void)
{
    struct runtime_config *config = runtime_configuration();
    return config && config->pid_filter_enabled;
}

// module_enabled provides a defensive event gate in addition to selective userspace attachment.
static __always_inline bool module_enabled(__u32 module)
{
    struct runtime_config *config = runtime_configuration();
    return config && (config->enabled_modules & module) != 0;
}

// pid_allowed applies exact TGID matching; fork propagation inserts descendants.
static __always_inline bool pid_allowed(__u32 tgid)
{
    __u8 *allowed;
    if (!pid_filter_enabled())
        return true;
    allowed = bpf_map_lookup_elem(&allowed_pids, &tgid);
    return allowed != NULL;
}

// syscall_kind_for_id translates architecture-specific numbers supplied by userspace.
static __always_inline __u32 syscall_kind_for_id(long id)
{
    struct runtime_config *config = runtime_configuration();
    if (!config)
        return AUDIT_SYSCALL_NONE;
#pragma unroll
    for (int index = 0; index < SYSCALL_SLOT_MAX; index++) {
        if (config->syscall_ids[index] >= 0 && id == config->syscall_ids[index])
            return index + 1;
    }
    return AUDIT_SYSCALL_NONE;
}

// syscall_module_enabled keeps the shared sys_enter/sys_exit seam cheap while allowing proc, file,
// and ops to be switched independently. Unknown syscalls never enter the audit state machines.
static __always_inline bool syscall_module_enabled(__u32 kind)
{
    if (kind == AUDIT_SYSCALL_EXECVE || kind == AUDIT_SYSCALL_EXECVEAT)
        return module_enabled(MODULE_PROC);
    if (kind == AUDIT_SYSCALL_OPENAT || kind == AUDIT_SYSCALL_OPENAT2 ||
        kind == AUDIT_SYSCALL_CLOSE)
        return module_enabled(MODULE_FILE);
    if (kind == AUDIT_SYSCALL_UNLINK || kind == AUDIT_SYSCALL_UNLINKAT ||
        kind == AUDIT_SYSCALL_RMDIR || kind == AUDIT_SYSCALL_KILL ||
        kind == AUDIT_SYSCALL_TKILL || kind == AUDIT_SYSCALL_TGKILL ||
        kind == AUDIT_SYSCALL_PIDFD_SEND_SIGNAL)
        return module_enabled(MODULE_OPS);
    return false;
}

// fill_header initializes common identity fields in every event payload.
static __always_inline void fill_header(struct audit_event_header *header, __u32 event_type)
{
    __u64 pid_tgid = bpf_get_current_pid_tgid();
    __u64 uid_gid = bpf_get_current_uid_gid();
    __builtin_memset(header, 0, sizeof(*header));
    header->timestamp_ns = bpf_ktime_get_boot_ns();
    header->event_type = event_type;
    header->pid = (__u32)(pid_tgid >> 32);
    header->tid = (__u32)pid_tgid;
    header->uid = (__u32)uid_gid;
    header->gid = (__u32)(uid_gid >> 32);
    bpf_get_current_comm(header->comm, sizeof(header->comm));
}

// reserve_ring_event allocates a typed RingBuffer record and tracks capacity failures.
static __always_inline void *reserve_ring_event(__u64 size)
{
    void *event = bpf_ringbuf_reserve(&events, size, 0);
    if (!event)
        increment_stat(STAT_RINGBUF_DROPPED);
    return event;
}

// capture_file_identity copies stable inode identity from hooks that cannot call bpf_d_path.
static __always_inline void capture_file_identity(struct file *file, __u64 *device,
                                                  __u64 *inode_number)
{
    struct inode *inode;
    if (!file)
        return;
    inode = BPF_CORE_READ(file, f_inode);
    if (inode) {
        *inode_number = BPF_CORE_READ(inode, i_ino);
        *device = BPF_CORE_READ(inode, i_sb, s_dev);
    }
}

// capture_file_path resolves a path only from verifier-allowlisted tracing hooks.
static __always_inline void capture_file_path(struct file *file, char *path,
                                              __u32 *path_offset, __u8 *resolved)
{
    long length;
    if (!file)
        return;
    length = bpf_d_path(&file->f_path, path, PATH_LEN);
    if (length > 0 && length <= PATH_LEN) {
        *path_offset = 0;
        *resolved = 1;
    }
}

// emit_process_event publishes fork payloads without the large argv buffer.
static __always_inline void emit_process_event(__u32 event_type, __u32 tgid, __u32 tid,
                                               const struct process_context *context)
{
    struct process_event *event = reserve_ring_event(sizeof(*event));
    if (!event)
        return;
    __builtin_memset(event, 0, sizeof(*event));
    fill_header(&event->header, event_type);
    event->header.pid = tgid;
    event->header.tid = tid;
    event->header.uid = context->uid;
    event->header.gid = context->gid;
    __builtin_memcpy(event->header.comm, context->comm, sizeof(event->header.comm));
    event->ppid = context->ppid;
    __builtin_memcpy(event->executable, context->executable, sizeof(event->executable));
    bpf_ringbuf_submit(event, 0);
    increment_stat(STAT_PROCESS_EMITTED);
}

// capture_exec_argv copies a verifier-bounded argv vector before the address space changes.
static __always_inline void capture_exec_argv(__u64 key, const char *const *argv)
{
    struct exec_pending *pending;
    const char *argument;
    __u32 offset = 0;
    bpf_map_update_elem(&pending_execs, &key, &empty_exec_pending, BPF_ANY);
    pending = bpf_map_lookup_elem(&pending_execs, &key);
    if (!pending || !argv)
        return;
#pragma unroll
    for (int index = 0; index < MAX_ARGC; index++) {
        __u32 remaining;
        __u32 read_size;
        long length;
        if (bpf_probe_read_user(&argument, sizeof(argument), &argv[index]) < 0) {
            pending->argv_truncated = 1;
            break;
        }
        if (!argument)
            break;
        if (offset >= MAX_ARGV_BYTES) {
            pending->argv_truncated = 1;
            break;
        }
        remaining = MAX_ARGV_BYTES - offset;
        read_size = remaining < MAX_ARG_LEN ? remaining : MAX_ARG_LEN;
        length = bpf_probe_read_user_str(pending->argv + offset, read_size, argument);
        if (length <= 0) {
            pending->argv_truncated = 1;
            break;
        }
        pending->argc++;
        if ((__u32)length >= read_size)
            pending->argv_truncated = 1;
        offset += (__u32)length;
        pending->argv_bytes = offset;
        if (pending->argv_truncated)
            break;
    }
    if (pending->argc == MAX_ARGC &&
        bpf_probe_read_user(&argument, sizeof(argument), &argv[MAX_ARGC]) == 0 && argument)
        pending->argv_truncated = 1;
}

// begin_syscall_audit stores scalar syscall arguments until the matching exit supplies its result.
//
// IMPORTANT: This helper must not receive or dereference the tracepoint ctx pointer. The BPF
// verifier only accepts direct, constant-offset loads from PTR_TO_CTX. Passing ctx through this
// large inlined switch allowed Clang to rewrite repeated ctx->args[] reads as "ctx + register",
// which Linux rejects with "dereference of modified ctx ptr" even when that register is a known
// constant. Keep this interface scalar-only and snapshot new syscall arguments in handle_sys_enter.
static __always_inline void begin_syscall_audit(__u32 syscall_kind,
                                                unsigned long arg0, unsigned long arg1,
                                                unsigned long arg2, unsigned long arg3)
{
    struct syscall_pending *pending;
    __u64 key = bpf_get_current_pid_tgid();
    __u32 tgid = (__u32)(key >> 32);
    __u32 zero = 0;
    if (!pid_allowed(tgid)) {
        increment_stat(STAT_FILTERED);
        return;
    }
    pending = bpf_map_lookup_elem(&syscall_scratch, &zero);
    if (!pending)
        return;
    __builtin_memset(pending, 0, sizeof(*pending));
    pending->syscall_kind = syscall_kind;
    switch (syscall_kind) {
    case AUDIT_SYSCALL_OPENAT:
        pending->kind = PENDING_OPEN;
        pending->dirfd = (__s32)arg0;
        pending->flags = arg2;
        pending->mode = arg3;
        bpf_probe_read_user_str(pending->requested_path, sizeof(pending->requested_path), (void *)arg1);
        break;
    case AUDIT_SYSCALL_OPENAT2:
        pending->kind = PENDING_OPEN;
        pending->dirfd = (__s32)arg0;
        bpf_probe_read_user_str(pending->requested_path, sizeof(pending->requested_path), (void *)arg1);
        if (arg3 >= sizeof(__u64))
            bpf_probe_read_user(&pending->flags, sizeof(pending->flags), (void *)arg2);
        if (arg3 >= sizeof(__u64) * 2)
            bpf_probe_read_user(&pending->mode, sizeof(pending->mode), (void *)(arg2 + sizeof(__u64)));
        if (arg3 >= sizeof(__u64) * 3)
            bpf_probe_read_user(&pending->resolve, sizeof(pending->resolve), (void *)(arg2 + sizeof(__u64) * 2));
        break;
    case AUDIT_SYSCALL_CLOSE:
        pending->kind = PENDING_CLOSE;
        pending->fd = (__u32)arg0;
        break;
    case AUDIT_SYSCALL_UNLINK:
        pending->kind = PENDING_UNLINK;
        pending->dirfd = -100;
        bpf_probe_read_user_str(pending->requested_path, sizeof(pending->requested_path), (void *)arg0);
        break;
    case AUDIT_SYSCALL_UNLINKAT:
        pending->kind = PENDING_UNLINK;
        pending->dirfd = (__s32)arg0;
        pending->flags = arg2;
        pending->directory_remove = (arg2 & AT_REMOVEDIR_VALUE) != 0;
        bpf_probe_read_user_str(pending->requested_path, sizeof(pending->requested_path), (void *)arg1);
        break;
    case AUDIT_SYSCALL_RMDIR:
        pending->kind = PENDING_UNLINK;
        pending->dirfd = -100;
        pending->directory_remove = 1;
        bpf_probe_read_user_str(pending->requested_path, sizeof(pending->requested_path), (void *)arg0);
        break;
    case AUDIT_SYSCALL_KILL:
        pending->kind = PENDING_SIGNAL;
        pending->target = (__s32)arg0;
        pending->signal = (__u32)arg1;
        if (pending->target > 0)
            pending->target_kind = SIGNAL_TARGET_PROCESS;
        else if (pending->target == 0)
            pending->target_kind = SIGNAL_TARGET_CURRENT_GROUP;
        else if (pending->target == -1)
            pending->target_kind = SIGNAL_TARGET_ALL;
        else
            pending->target_kind = SIGNAL_TARGET_PROCESS_GROUP;
        break;
    case AUDIT_SYSCALL_TKILL:
        pending->kind = PENDING_SIGNAL;
        pending->target = (__s32)arg0;
        pending->target_tid = (__s32)arg0;
        pending->signal = (__u32)arg1;
        pending->target_kind = SIGNAL_TARGET_THREAD;
        break;
    case AUDIT_SYSCALL_TGKILL:
        pending->kind = PENDING_SIGNAL;
        pending->target = (__s32)arg1;
        pending->target_tgid = (__s32)arg0;
        pending->target_tid = (__s32)arg1;
        pending->signal = (__u32)arg2;
        pending->target_kind = SIGNAL_TARGET_THREAD_GROUP;
        break;
    case AUDIT_SYSCALL_PIDFD_SEND_SIGNAL:
        pending->kind = PENDING_SIGNAL;
        pending->target = (__s32)arg0;
        pending->signal = (__u32)arg1;
        pending->target_kind = SIGNAL_TARGET_PIDFD;
        break;
    default:
        return;
    }
    bpf_map_update_elem(&pending_syscalls, &key, pending, BPF_ANY);
}

// handle_sys_enter captures supported syscall arguments and pre-exec argv.
SEC("tracepoint/raw_syscalls/sys_enter")
int handle_sys_enter(struct trace_event_raw_sys_enter *ctx)
{
    __u32 kind = syscall_kind_for_id(ctx->id);
    __u64 pid_tgid = bpf_get_current_pid_tgid();
    __u32 tgid = (__u32)(pid_tgid >> 32);

    if (!syscall_module_enabled(kind))
        return 0;

    // Verifier constraint: every PTR_TO_CTX read must use a compile-time constant offset.
    // Volatile snapshots force Clang to emit four direct loads from ctx before branching. Do not
    // replace these with a conditional ctx->args[index] expression and do not pass ctx to helpers;
    // both patterns can be optimized into a forbidden "ctx + register" dereference.
    volatile unsigned long arg0 = ctx->args[0];
    volatile unsigned long arg1 = ctx->args[1];
    volatile unsigned long arg2 = ctx->args[2];
    volatile unsigned long arg3 = ctx->args[3];

    if (kind == AUDIT_SYSCALL_EXECVE || kind == AUDIT_SYSCALL_EXECVEAT) {
        const char *const *argv;
        if (!pid_allowed(tgid)) {
            increment_stat(STAT_FILTERED);
            return 0;
        }
        // Select between scalar snapshots. A ternary over ctx->args[] recreates a variable ctx offset.
        if (kind == AUDIT_SYSCALL_EXECVE)
            argv = (const char *const *)arg1;
        else
            argv = (const char *const *)arg2;
        capture_exec_argv(pid_tgid, argv);
    } else {
        begin_syscall_audit(kind, arg0, arg1, arg2, arg3);
    }
    return 0;
}

// emit_file_syscall_event publishes open, close, and deletion attempts with exit status.
static __always_inline void emit_file_syscall_event(struct syscall_pending *pending, long result)
{
    struct file_event *event;
    __u32 event_type;
    if (pending->kind == PENDING_OPEN)
        event_type = EVENT_FILE_OPEN;
    else if (pending->kind == PENDING_CLOSE)
        event_type = EVENT_FILE_CLOSE;
    else if (pending->directory_remove)
        event_type = EVENT_DIRECTORY_REMOVE;
    else
        event_type = EVENT_FILE_UNLINK;
    event = reserve_ring_event(sizeof(*event));
    if (!event)
        return;
    __builtin_memset(event, 0, sizeof(*event));
    fill_header(&event->header, event_type);
    event->dirfd = pending->dirfd;
    event->flags = pending->flags;
    event->mode = pending->mode;
    event->resolve = pending->resolve;
    event->result = result;
    event->fd = pending->kind == PENDING_OPEN && result >= 0 ? (__u32)result : pending->fd;
    event->syscall_kind = pending->syscall_kind;
    event->success = result >= 0;
    if (result < 0)
        event->error_number = (__s32)-result;
    event->device = pending->device;
    event->inode = pending->inode;
    event->path_offset = pending->path_offset;
    event->path_resolved = pending->path_resolved;
    __builtin_memcpy(event->requested_path, pending->requested_path, sizeof(event->requested_path));
    __builtin_memcpy(event->path, pending->path, sizeof(event->path));
    bpf_ringbuf_submit(event, 0);
    if (event_type == EVENT_FILE_OPEN)
        increment_stat(STAT_FILE_OPEN_EMITTED);
    else if (event_type == EVENT_FILE_CLOSE)
        increment_stat(STAT_FILE_CLOSE_EMITTED);
    else
        increment_stat(STAT_UNLINK_EMITTED);
}

// emit_signal_event publishes the result of an actual signal delivery syscall.
static __always_inline void emit_signal_event(struct syscall_pending *pending, long result)
{
    struct signal_event *event = reserve_ring_event(sizeof(*event));
    if (!event)
        return;
    __builtin_memset(event, 0, sizeof(*event));
    fill_header(&event->header, EVENT_SIGNAL_SEND);
    event->target = pending->target;
    event->result = result;
    event->syscall_kind = pending->syscall_kind;
    event->target_tgid = pending->target_tgid;
    event->target_tid = pending->target_tid;
    event->signal = pending->signal;
    event->target_kind = pending->target_kind;
    event->success = result >= 0;
    if (result < 0)
        event->error_number = (__s32)-result;
    bpf_ringbuf_submit(event, 0);
    increment_stat(STAT_SIGNAL_SEND_EMITTED);
}

// handle_sys_exit completes syscall events and removes failed exec argv state.
SEC("tracepoint/raw_syscalls/sys_exit")
int handle_sys_exit(struct trace_event_raw_sys_exit *ctx)
{
    __u64 key = bpf_get_current_pid_tgid();
    __u32 kind = syscall_kind_for_id(ctx->id);
    struct syscall_pending *pending;
    if (!syscall_module_enabled(kind))
        return 0;
    if (kind == AUDIT_SYSCALL_EXECVE || kind == AUDIT_SYSCALL_EXECVEAT) {
        bpf_map_delete_elem(&pending_execs, &key);
        return 0;
    }
    pending = bpf_map_lookup_elem(&pending_syscalls, &key);
    if (!pending)
        return 0;
    if (pending->kind == PENDING_SIGNAL)
        emit_signal_event(pending, ctx->ret);
    else
        emit_file_syscall_event(pending, ctx->ret);
    bpf_map_delete_elem(&pending_syscalls, &key);
    return 0;
}

// enrich_open_identity is shared by the trampoline and kretprobe backends. Kretprobes receive
// only the return register, which is sufficient here because pending_syscalls already contains
// the open arguments captured at raw_syscalls/sys_enter.
static __always_inline int enrich_open_identity(struct file *file)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct syscall_pending *pending = bpf_map_lookup_elem(&pending_syscalls, &key);
    if (!pending || pending->kind != PENDING_OPEN || !file ||
        (__u64)file >= (__u64)-MAX_ERRNO_VALUE)
        return 0;
    capture_file_identity(file, &pending->device, &pending->inode);
    return 0;
}

// handle_do_filp_open enriches a successful open syscall with kernel-resolved identity.
SEC("fexit/do_filp_open")
int BPF_PROG(handle_do_filp_open, int dfd, struct filename *pathname,
             const struct open_flags *open_flags, struct file *file)
{
    return enrich_open_identity(file);
}

// ARM64 gained BPF trampolines after upstream Linux 5.10. This kretprobe variant preserves the
// stable file identity on kernels without fexit support; it intentionally does not call bpf_d_path.
SEC("kretprobe/do_filp_open")
int BPF_KRETPROBE(handle_do_filp_open_kretprobe, struct file *file)
{
    return enrich_open_identity(file);
}

// handle_security_file_open resolves the final open path from an allowlisted hook.
SEC("fentry/security_file_open")
int BPF_PROG(handle_security_file_open, struct file *file)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct syscall_pending *pending = bpf_map_lookup_elem(&pending_syscalls, &key);
    if (!pending || pending->kind != PENDING_OPEN)
        return 0;
    capture_file_identity(file, &pending->device, &pending->inode);
    capture_file_path(file, pending->path, &pending->path_offset, &pending->path_resolved);
    return 0;
}

// probe_trampoline is loaded and attached temporarily by userspace before the audit collection.
// Keep it side-effect free: its only purpose is to prove that this kernel/architecture supports
// BPF trampoline programs, rather than guessing from uname or distribution backport history.
SEC("fentry/security_file_open")
int BPF_PROG(probe_trampoline, struct file *file)
{
    return 0;
}

// enrich_close_identity is shared by close backends. The fallback retains device/inode but leaves
// path_resolved=false because bpf_d_path is not available to ordinary kprobe programs.
static __always_inline int enrich_close_identity(struct file *file, bool resolve_path)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct syscall_pending *pending = bpf_map_lookup_elem(&pending_syscalls, &key);
    if (!pending || pending->kind != PENDING_CLOSE)
        return 0;
    capture_file_identity(file, &pending->device, &pending->inode);
    if (resolve_path)
        capture_file_path(file, pending->path, &pending->path_offset, &pending->path_resolved);
    return 0;
}

// handle_filp_close enriches close before the file reference is dropped.
SEC("fentry/filp_close")
int BPF_PROG(handle_filp_close, struct file *file, fl_owner_t id)
{
    return enrich_close_identity(file, true);
}

SEC("kprobe/filp_close")
int BPF_KPROBE(handle_filp_close_kprobe, struct file *file)
{
    return enrich_close_identity(file, false);
}

// begin_io stores file identity and requested bytes for an fexit result.
static __always_inline int begin_io(void *map, struct file *file, __u64 requested_bytes)
{
    struct io_pending *pending;
    __u64 key = bpf_get_current_pid_tgid();
    __u32 tgid = (__u32)(key >> 32);
    __u32 zero = 0;
    if (!module_enabled(MODULE_FILE))
        return 0;
    if (!pid_allowed(tgid)) {
        increment_stat(STAT_FILTERED);
        return 0;
    }
    pending = bpf_map_lookup_elem(&io_scratch, &zero);
    if (!pending)
        return 0;
    __builtin_memset(pending, 0, sizeof(*pending));
    pending->requested_bytes = requested_bytes;
    capture_file_identity(file, &pending->device, &pending->inode);
    bpf_map_update_elem(map, &key, pending, BPF_ANY);
    return 0;
}

// handle_security_file_permission resolves paths for pending read/write operations.
SEC("fentry/security_file_permission")
int BPF_PROG(handle_security_file_permission, struct file *file, int mask)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct io_pending *pending;

    pending = bpf_map_lookup_elem(&pending_reads, &key);
    if (pending) {
        capture_file_identity(file, &pending->device, &pending->inode);
        capture_file_path(file, pending->path, &pending->path_offset, &pending->path_resolved);
    }
    pending = bpf_map_lookup_elem(&pending_writes, &key);
    if (pending) {
        capture_file_identity(file, &pending->device, &pending->inode);
        capture_file_path(file, pending->path, &pending->path_offset, &pending->path_resolved);
    }
    return 0;
}

// aggregate_file_io merges positive-byte operations before allocating any ringbuf space.
// XADD is available on 5.10; tracing programs cannot rely on bpf_spin_lock or newer atomic opcodes.
static __noinline int aggregate_file_io(struct io_pending *pending, __u32 event_type, __u64 bytes)
{
    __u32 zero = 0;
    struct file_aggregate_control *control = bpf_map_lookup_elem(&file_aggregate_control_map, &zero);
    struct file_aggregate_value *scratch, *value;
    struct file_aggregate_key key = {};
    __u64 interval = file_aggregate_interval_ns;
    if (!control || !interval)
        return 0;
    key.pid = bpf_get_current_pid_tgid() >> 32;
    key.device = pending->device;
    key.inode = pending->inode;
    key.event_type = event_type == EVENT_FILE_READ ? EVENT_FILE_READ_AGGREGATE : EVENT_FILE_WRITE_AGGREGATE;
#pragma unroll
    for (int attempt = 0; attempt < 4; attempt++) {
        __u64 now = bpf_ktime_get_boot_ns() + file_aggregate_wall_offset_ns;
        __u64 minimum = *(volatile __u64 *)&control->min_window_ns;
        if (minimum == ~0ULL)
            return 0; // Producer links were detached for graceful shutdown.
        key.window_start_ns = now - now % interval;
        if (key.window_start_ns < minimum)
            key.window_start_ns = minimum;
        value = bpf_map_lookup_elem(&file_aggregates, &key);
        if (!value) {
            scratch = bpf_map_lookup_elem(&file_aggregate_scratch, &zero);
            if (!scratch)
                goto lost;
            __builtin_memset(scratch, 0, sizeof(*scratch));
            fill_header(&scratch->event.header, key.event_type);
            scratch->event.window_start_ns = key.window_start_ns;
            scratch->event.window_end_ns = key.window_start_ns + interval;
            scratch->event.device = key.device;
            scratch->event.inode = key.inode;
            scratch->event.path_offset = pending->path_offset;
            scratch->event.path_resolved = pending->path_resolved;
            __builtin_memcpy(scratch->event.path, pending->path, sizeof(scratch->event.path));
            bpf_map_update_elem(&file_aggregates, &key, scratch, BPF_NOEXIST);
            value = bpf_map_lookup_elem(&file_aggregates, &key);
            if (!value)
                goto lost;
        }
        // Register the writer BEFORE checking the seal. A closed window can only be
        // exported when writers == 0; late holders must retry in the new window.
        __sync_fetch_and_add(&value->writers, 1);
        if (key.window_start_ns < *(volatile __u64 *)&control->min_window_ns) {
            __sync_fetch_and_add(&value->writers, -1);
            continue;
        }
        __sync_fetch_and_add(&value->event.operations, 1);
        __sync_fetch_and_add(&value->event.bytes, bytes);
        __sync_fetch_and_add(&value->writers, -1);
        increment_stat(STAT_FILE_IO_AGGREGATED);
        return 0;
    }
 lost:
    increment_stat(STAT_FILE_AGGREGATE_DROPPED);
    return 0;
}

// flush_file_aggregate_once exports only a sealed, quiescent window. Ring pressure
// leaves the map entry intact for retry, rather than losing or resetting its counters.
static __always_inline int flush_file_aggregate_once(struct file_aggregate_request *request,
                                                     struct file_aggregate_control *control)
{
    struct file_aggregate_value *value;
    if (request->key.window_start_ns >= *(volatile __u64 *)&control->min_window_ns)
        return 1;
    value = bpf_map_lookup_elem(&file_aggregates, &request->key);
    if (!value)
        return 2;
    // A 5.10-compatible atomic RMW synchronizes with producers before the quiescence check.
    __u64 barrier_zero = 0;
    // Prevent LLVM replacing ADD 0 with atomic OR 0 (which requires Linux >= 5.12).
    asm volatile("" : "+r"(barrier_zero));
    __sync_fetch_and_add(&value->writers, barrier_zero);
    if (*(volatile __u64 *)&value->writers)
        return 1;
    if (!value->event.operations) {
        bpf_map_delete_elem(&file_aggregates, &request->key);
        return 2;
    }
    if (bpf_ringbuf_output(&events, &value->event, sizeof(value->event), 0)) {
        increment_stat(STAT_FILE_AGGREGATE_DEFERRED);
        return 1;
    }
    increment_stat(request->key.event_type == EVENT_FILE_READ_AGGREGATE ?
                   STAT_FILE_READ_EMITTED : STAT_FILE_WRITE_EMITTED);
    bpf_map_delete_elem(&file_aggregates, &request->key);
    return 0;
}

// Userspace schedules this program with BPF_PROG_TEST_RUN, supported on socket
// filters on 5.10. No network attachment is made and no per-I/O userspace request is needed.
SEC("socket/file_aggregate_flush")
int handle_file_aggregate_flush(struct __sk_buff *skb)
{
    struct file_aggregate_request request = {};
    __u32 zero = 0;
    struct file_aggregate_control *control = bpf_map_lookup_elem(&file_aggregate_control_map, &zero);
    int result;
    if (!control || bpf_skb_load_bytes(skb, 0, &request, sizeof(request)))
        return 3;
    // Test-run may retry after EINTR. The request token makes export idempotent.
    if (request.request_id && control->last_request_id == request.request_id)
        return control->last_result;
    if (!request.key.event_type) {
        // Publish the seal with a real 64-bit atomic store-equivalent. A userspace
        // map-value memcpy could tear a changing timestamp on another CPU.
        __u64 previous = *(volatile __u64 *)&control->min_window_ns;
        if (request.key.window_start_ns >= previous) {
            __u64 delta = request.key.window_start_ns - previous;
            asm volatile("" : "+r"(delta));
            __sync_fetch_and_add(&control->min_window_ns, delta);
        }
        result = 2;
    } else {
        result = flush_file_aggregate_once(&request, control);
    }
    control->last_result = result;
    control->last_request_id = request.request_id;
    return result;
}

// finish_io emits only completed positive-byte reads and writes.
static __always_inline int finish_io(void *map, __u32 event_type, long result)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct io_pending *pending = bpf_map_lookup_elem(map, &key);
    struct file_event *event;
    if (!pending)
        return 0;
    if (result <= 0) {
        bpf_map_delete_elem(map, &key);
        return 0;
    }
    if (file_aggregate_interval_ns) {
        aggregate_file_io(pending, event_type, (__u64)result);
        bpf_map_delete_elem(map, &key);
        return 0;
    }
    event = reserve_ring_event(sizeof(*event));
    if (event) {
        __builtin_memset(event, 0, sizeof(*event));
        fill_header(&event->header, event_type);
        event->requested_bytes = pending->requested_bytes;
        event->bytes = (__u64)result;
        event->device = pending->device;
        event->inode = pending->inode;
        event->path_offset = pending->path_offset;
        event->path_resolved = pending->path_resolved;
        event->success = 1;
        event->result = result;
        __builtin_memcpy(event->path, pending->path, sizeof(event->path));
        bpf_ringbuf_submit(event, 0);
        increment_stat(event_type == EVENT_FILE_READ ? STAT_FILE_READ_EMITTED : STAT_FILE_WRITE_EMITTED);
    }
    bpf_map_delete_elem(map, &key);
    return 0;
}

// handle_rw_verify_area records the imported total length for scalar and vector I/O.
SEC("fentry/rw_verify_area")
int BPF_PROG(handle_rw_verify_area, int read_write, struct file *file,
             const loff_t *position, size_t count)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct io_pending *pending;

    if (read_write == 0)
        pending = bpf_map_lookup_elem(&pending_reads, &key);
    else
        pending = bpf_map_lookup_elem(&pending_writes, &key);
    if (pending) {
        pending->requested_bytes = count;
        capture_file_identity(file, &pending->device, &pending->inode);
    }
    return 0;
}

// VFS scalar and vector entry/exit pairs preserve file identity until the result is known.
SEC("fentry/vfs_read")
int BPF_PROG(handle_vfs_read_enter, struct file *file, char *buffer, size_t count, loff_t *position)
{
    return begin_io(&pending_reads, file, count);
}

SEC("fexit/vfs_read")
int BPF_PROG(handle_vfs_read_exit, struct file *file, char *buffer, size_t count,
             loff_t *position, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("fentry/vfs_write")
int BPF_PROG(handle_vfs_write_enter, struct file *file, const char *buffer,
             size_t count, loff_t *position)
{
    return begin_io(&pending_writes, file, count);
}

SEC("fexit/vfs_write")
int BPF_PROG(handle_vfs_write_exit, struct file *file, const char *buffer,
             size_t count, loff_t *position, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

SEC("fentry/vfs_iter_read")
int BPF_PROG(handle_vfs_iter_read_enter, struct file *file, struct iov_iter *iterator,
             loff_t *position, rwf_t flags)
{
    return begin_io(&pending_reads, file, BPF_CORE_READ(iterator, count));
}

SEC("fexit/vfs_iter_read")
int BPF_PROG(handle_vfs_iter_read_exit, struct file *file, struct iov_iter *iterator,
             loff_t *position, rwf_t flags, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("fentry/vfs_iter_write")
int BPF_PROG(handle_vfs_iter_write_enter, struct file *file, struct iov_iter *iterator,
             loff_t *position, rwf_t flags)
{
    return begin_io(&pending_writes, file, BPF_CORE_READ(iterator, count));
}

SEC("fexit/vfs_iter_write")
int BPF_PROG(handle_vfs_iter_write_exit, struct file *file, struct iov_iter *iterator,
             loff_t *position, rwf_t flags, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

// vfs_readv/vfs_writev cover readv, writev, preadv, and pwritev syscall families.
SEC("fentry/vfs_readv")
int BPF_PROG(handle_vfs_readv_enter, struct file *file, const struct iovec *vector,
             unsigned long vector_length, loff_t *position, rwf_t flags)
{
    return begin_io(&pending_reads, file, 0);
}

SEC("fexit/vfs_readv")
int BPF_PROG(handle_vfs_readv_exit, struct file *file, const struct iovec *vector,
             unsigned long vector_length, loff_t *position, rwf_t flags, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("fentry/vfs_writev")
int BPF_PROG(handle_vfs_writev_enter, struct file *file, const struct iovec *vector,
             unsigned long vector_length, loff_t *position, rwf_t flags)
{
    return begin_io(&pending_writes, file, 0);
}

SEC("fexit/vfs_writev")
int BPF_PROG(handle_vfs_writev_exit, struct file *file, const struct iovec *vector,
             unsigned long vector_length, loff_t *position, rwf_t flags, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

// The kprobe/kretprobe file backend mirrors the VFS entry/exit state machine without relying on
// BPF trampolines. PT_REGS access is architecture-specific, so bpf2go must compile separate amd64
// and arm64 objects. These programs capture stable identity and byte counts, but never call
// bpf_d_path; unresolved paths are represented honestly by path_resolved=false.
SEC("kprobe/rw_verify_area")
int BPF_KPROBE(handle_rw_verify_area_kprobe, int read_write, struct file *file,
               const loff_t *position, size_t count)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct io_pending *pending;

    if (read_write == 0)
        pending = bpf_map_lookup_elem(&pending_reads, &key);
    else
        pending = bpf_map_lookup_elem(&pending_writes, &key);
    if (pending) {
        pending->requested_bytes = count;
        capture_file_identity(file, &pending->device, &pending->inode);
    }
    return 0;
}

SEC("kprobe/vfs_read")
int BPF_KPROBE(handle_vfs_read_enter_kprobe, struct file *file, char *buffer,
               size_t count, loff_t *position)
{
    return begin_io(&pending_reads, file, count);
}

SEC("kretprobe/vfs_read")
int BPF_KRETPROBE(handle_vfs_read_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("kprobe/vfs_write")
int BPF_KPROBE(handle_vfs_write_enter_kprobe, struct file *file, const char *buffer,
               size_t count, loff_t *position)
{
    return begin_io(&pending_writes, file, count);
}

SEC("kretprobe/vfs_write")
int BPF_KRETPROBE(handle_vfs_write_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

SEC("kprobe/vfs_iter_read")
int BPF_KPROBE(handle_vfs_iter_read_enter_kprobe, struct file *file,
               struct iov_iter *iterator, loff_t *position, rwf_t flags)
{
    return begin_io(&pending_reads, file, BPF_CORE_READ(iterator, count));
}

SEC("kretprobe/vfs_iter_read")
int BPF_KRETPROBE(handle_vfs_iter_read_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("kprobe/vfs_iter_write")
int BPF_KPROBE(handle_vfs_iter_write_enter_kprobe, struct file *file,
               struct iov_iter *iterator, loff_t *position, rwf_t flags)
{
    return begin_io(&pending_writes, file, BPF_CORE_READ(iterator, count));
}

SEC("kretprobe/vfs_iter_write")
int BPF_KRETPROBE(handle_vfs_iter_write_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

SEC("kprobe/vfs_readv")
int BPF_KPROBE(handle_vfs_readv_enter_kprobe, struct file *file,
               const struct iovec *vector, unsigned long vector_length,
               loff_t *position, rwf_t flags)
{
    return begin_io(&pending_reads, file, 0);
}

SEC("kretprobe/vfs_readv")
int BPF_KRETPROBE(handle_vfs_readv_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_reads, EVENT_FILE_READ, result);
}

SEC("kprobe/vfs_writev")
int BPF_KPROBE(handle_vfs_writev_enter_kprobe, struct file *file,
               const struct iovec *vector, unsigned long vector_length,
               loff_t *position, rwf_t flags)
{
    return begin_io(&pending_writes, file, 0);
}

SEC("kretprobe/vfs_writev")
int BPF_KRETPROBE(handle_vfs_writev_exit_kretprobe, ssize_t result)
{
    return finish_io(&pending_writes, EVENT_FILE_WRITE, result);
}

// handle_process_fork records new process leaders and propagates PID authorization.
SEC("raw_tracepoint/sched_process_fork")
int handle_process_fork(struct bpf_raw_tracepoint_args *ctx)
{
    struct task_struct *parent = (struct task_struct *)ctx->args[0];
    struct task_struct *child = (struct task_struct *)ctx->args[1];
    struct process_context child_context = {};
    struct process_context *parent_context;
    const struct cred *cred;
    __u32 parent_tgid;
    __u32 child_tgid;
    __u32 child_tid;
    __u8 one = 1;
    bool emit_event = module_enabled(MODULE_PROC);
    if (!emit_event && !pid_filter_enabled())
        return 0;
    if (!parent || !child)
        return 0;
    parent_tgid = BPF_CORE_READ(parent, tgid);
    child_tgid = BPF_CORE_READ(child, tgid);
    child_tid = BPF_CORE_READ(child, pid);
    if (child_tgid == 0 || child_tid != child_tgid)
        return 0;
    if (!pid_allowed(parent_tgid)) {
        increment_stat(STAT_FILTERED);
        return 0;
    }
    if (pid_filter_enabled())
        bpf_map_update_elem(&allowed_pids, &child_tgid, &one, BPF_ANY);
    child_context.start_time_ns = BPF_CORE_READ(child, start_boottime);
    child_context.ppid = parent_tgid;
    cred = BPF_CORE_READ(child, cred);
    if (cred) {
        child_context.uid = BPF_CORE_READ(cred, uid.val);
        child_context.gid = BPF_CORE_READ(cred, gid.val);
    }
    BPF_CORE_READ_INTO(&child_context.comm, child, comm);
    parent_context = bpf_map_lookup_elem(&process_contexts, &parent_tgid);
    if (parent_context)
        bpf_probe_read_kernel(child_context.executable, sizeof(child_context.executable), parent_context->executable);
    bpf_map_update_elem(&process_contexts, &child_tgid, &child_context, BPF_ANY);
    if (emit_event)
        emit_process_event(EVENT_PROCESS_FORK, child_tgid, child_tid, &child_context);
    return 0;
}

// handle_process_exec emits a successful exec and consumes the pre-exec argv snapshot.
SEC("tracepoint/sched/sched_process_exec")
int handle_process_exec(struct trace_event_raw_sched_process_exec *ctx)
{
    struct task_struct *task = (struct task_struct *)bpf_get_current_task();
    struct process_context process_context = {};
    struct process_context *existing;
    struct exec_pending *pending;
    struct exec_event *event;
    __u64 pid_tgid = bpf_get_current_pid_tgid();
    __u64 exec_key;
    __u64 uid_gid = bpf_get_current_uid_gid();
    __u32 tgid = (__u32)(pid_tgid >> 32);
    __u32 tid = (__u32)pid_tgid;
    __u32 filename_offset;
    if (!module_enabled(MODULE_PROC))
        return 0;
    if (tid != tgid)
        return 0;
    if (!pid_allowed(tgid)) {
        increment_stat(STAT_FILTERED);
        return 0;
    }
    existing = bpf_map_lookup_elem(&process_contexts, &tgid);
    if (existing)
        bpf_probe_read_kernel(&process_context, sizeof(process_context), existing);
    if (process_context.start_time_ns == 0)
        process_context.start_time_ns = BPF_CORE_READ(task, start_boottime);
    BPF_CORE_READ_INTO(&process_context.ppid, task, real_parent, tgid);
    process_context.uid = (__u32)uid_gid;
    process_context.gid = (__u32)(uid_gid >> 32);
    bpf_get_current_comm(process_context.comm, sizeof(process_context.comm));
    filename_offset = ctx->__data_loc_filename & 0xffff;
    bpf_probe_read_str(process_context.executable, sizeof(process_context.executable), (void *)ctx + filename_offset);
    bpf_map_update_elem(&process_contexts, &tgid, &process_context, BPF_ANY);
    exec_key = ((__u64)tgid << 32) | (__u32)ctx->old_pid;
    pending = bpf_map_lookup_elem(&pending_execs, &exec_key);
    if (!pending)
        pending = (struct exec_pending *)&empty_exec_pending;
    event = reserve_ring_event(sizeof(*event));
    if (event) {
        fill_header(&event->header, EVENT_PROCESS_EXEC);
        event->ppid = process_context.ppid;
        event->argc = pending->argc;
        event->argv_truncated = pending->argv_truncated;
        event->reserved = 0;
        __builtin_memcpy(event->executable, process_context.executable, sizeof(event->executable));
        // Avoid expanding the 16 KiB copy beyond the BPF branch instruction range.
        if (bpf_probe_read_kernel(event->argv, sizeof(event->argv), pending->argv)) {
            event->argc = 0;
            event->argv_truncated = 1;
        }
        if (event->argv_truncated)
            increment_stat(STAT_EXEC_ARGV_TRUNCATED);
        bpf_ringbuf_submit(event, 0);
        increment_stat(STAT_PROCESS_EMITTED);
    }
    bpf_map_delete_elem(&pending_execs, &exec_key);
    return 0;
}

// handle_process_exit records final status for a process leader and releases state.
SEC("tracepoint/sched/sched_process_exit")
int handle_process_exit(struct trace_event_raw_sched_process_template *ctx)
{
    struct task_struct *task = (struct task_struct *)bpf_get_current_task();
    struct process_context process_context = {};
    struct process_context *stored_context;
    struct process_event *event;
    __u64 pid_tgid = bpf_get_current_pid_tgid();
    __u64 uid_gid = bpf_get_current_uid_gid();
    __u64 start_time_ns;
    __u32 raw_exit_code;
    __u32 tgid = (__u32)(pid_tgid >> 32);
    __u32 tid = (__u32)pid_tgid;
    if (tid != tgid)
        return 0;
    if (!pid_allowed(tgid)) {
        increment_stat(STAT_FILTERED);
        return 0;
    }
    // With proc disabled this hook is still an internal PID-scope dependency. Cleanup must happen
    // before returning or a reused TGID could inherit stale authorization.
    if (!module_enabled(MODULE_PROC)) {
        bpf_map_delete_elem(&process_contexts, &tgid);
        if (pid_filter_enabled())
            bpf_map_delete_elem(&allowed_pids, &tgid);
        return 0;
    }
    stored_context = bpf_map_lookup_elem(&process_contexts, &tgid);
    if (stored_context)
        bpf_probe_read_kernel(&process_context, sizeof(process_context), stored_context);
    else {
        process_context.start_time_ns = BPF_CORE_READ(task, start_boottime);
        BPF_CORE_READ_INTO(&process_context.ppid, task, real_parent, tgid);
        process_context.uid = (__u32)uid_gid;
        process_context.gid = (__u32)(uid_gid >> 32);
        bpf_get_current_comm(process_context.comm, sizeof(process_context.comm));
    }
    event = reserve_ring_event(sizeof(*event));
    if (event) {
        __builtin_memset(event, 0, sizeof(*event));
        fill_header(&event->header, EVENT_PROCESS_EXIT);
        event->header.uid = process_context.uid;
        event->header.gid = process_context.gid;
        __builtin_memcpy(event->header.comm, process_context.comm, sizeof(event->header.comm));
        event->ppid = process_context.ppid;
        __builtin_memcpy(event->executable, process_context.executable, sizeof(event->executable));
        start_time_ns = process_context.start_time_ns;
        if (start_time_ns && event->header.timestamp_ns >= start_time_ns)
            event->duration_ns = event->header.timestamp_ns - start_time_ns;
        raw_exit_code = BPF_CORE_READ(task, exit_code);
        event->signal = raw_exit_code & 0x7f;
        event->core_dumped = (raw_exit_code & 0x80) != 0;
        if (event->signal == 0) {
            event->has_exit_code = 1;
            event->exit_code = (raw_exit_code >> 8) & 0xff;
        }
        bpf_ringbuf_submit(event, 0);
        increment_stat(STAT_PROCESS_EMITTED);
    }
    bpf_map_delete_elem(&process_contexts, &tgid);
    if (pid_filter_enabled())
        bpf_map_delete_elem(&allowed_pids, &tgid);
    return 0;
}

// ssh_start_ticks matches /proc stat's USER_HZ=100 starttime on supported Linux ABIs.
static __always_inline __u64 ssh_start_ticks(struct task_struct *task)
{
    return BPF_CORE_READ(task, start_boottime) / 10000000ULL;
}

// current_ssh_session rejects stale PID entries before reading or emitting any input.
static __always_inline struct ssh_session *current_ssh_session(void)
{
    __u32 pid = bpf_get_current_pid_tgid() >> 32;
    struct ssh_session *session = bpf_map_lookup_elem(&ssh_sessions, &pid);
    struct task_struct *task = (void *)bpf_get_current_task();
    if (!module_enabled(MODULE_SSH) || !session ||
        session->start_ticks != ssh_start_ticks(task))
        return NULL;
    return session;
}

// ensure_ssh_session is called only by probes attached to an OpenSSH server executable.
static __always_inline struct ssh_session *ensure_ssh_session(void)
{
    __u32 pid = bpf_get_current_pid_tgid() >> 32;
    struct task_struct *task = (void *)bpf_get_current_task();
    struct ssh_session *session;
    struct ssh_session initial = {};
    if (!module_enabled(MODULE_SSH) || !pid_allowed(pid))
        return NULL;
    session = current_ssh_session();
    if (session)
        return session;
    initial.start_ticks = ssh_start_ticks(task);
    initial.sshd_pid = pid;
    initial.socket_fd = -1;
    bpf_map_update_elem(&ssh_sessions, &pid, &initial, BPF_ANY);
    return bpf_map_lookup_elem(&ssh_sessions, &pid);
}

// emit_ssh_control_event requests rescan/cleanup without exposing terminal contents.
static __always_inline void emit_ssh_control_event(__u32 type, __u32 pid, __u32 parent)
{
    struct ssh_control_event *event = reserve_ring_event(sizeof(*event));
    if (!event)
        return;
    fill_header(&event->header, type);
    event->subject_pid = pid;
    event->parent_pid = parent;
    bpf_ringbuf_submit(event, 0);
}

// handle_ssh_process_fork propagates connection metadata before a child can execute a command.
SEC("raw_tracepoint/sched_process_fork")
int handle_ssh_process_fork(struct bpf_raw_tracepoint_args *ctx)
{
    struct task_struct *parent = (void *)ctx->args[0];
    struct task_struct *child = (void *)ctx->args[1];
    __u32 ppid = BPF_CORE_READ(parent, tgid);
    __u32 pid = BPF_CORE_READ(child, tgid);
    struct ssh_session *existing;
    struct ssh_session inherited;
    if (!module_enabled(MODULE_SSH) || pid == ppid || !pid_allowed(ppid))
        return 0;
    existing = bpf_map_lookup_elem(&ssh_sessions, &ppid);
    if (!existing || existing->start_ticks != ssh_start_ticks(parent))
        return 0;
    inherited = *existing;
    inherited.start_ticks = ssh_start_ticks(child);
    bpf_map_update_elem(&ssh_sessions, &pid, &inherited, BPF_ANY);
    emit_ssh_control_event(EVENT_SSH_SESSION_REFRESH, pid, ppid);
    return 0;
}

// handle_ssh_process_exit removes generation-bound process and thread state.
SEC("tracepoint/sched/sched_process_exit")
int handle_ssh_process_exit(struct trace_event_raw_sched_process_template *ctx)
{
    __u64 thread = bpf_get_current_pid_tgid();
    __u32 pid = thread >> 32;
    bpf_map_delete_elem(&ssh_input_calls, &thread);
    if (current_ssh_session() && (__u32)thread == pid) {
        emit_ssh_control_event(EVENT_SSH_SESSION_EXIT, pid, 0);
        bpf_map_delete_elem(&ssh_sessions, &pid);
    }
    return 0;
}

// ssh_shell_type matches the shell's stat identity, not its process title or shared library.
static __always_inline struct ssh_parser_profile *ssh_shell_profile(void)
{
    struct task_struct *task = (void *)bpf_get_current_task();
    struct file *executable = BPF_CORE_READ(task, mm, exe_file);
    struct ssh_binary_key key = {};
    struct inode *inode;
    struct super_block *sb;

    if (!executable)
        return 0;
    inode = BPF_CORE_READ(executable, f_inode);
    if (!inode)
        return 0;
    sb = BPF_CORE_READ(inode, i_sb);
    if (!sb)
        return 0;
    key.inode = BPF_CORE_READ(inode, i_ino);
    if (BPF_CORE_READ(sb, s_magic) == SSH_BTRFS_SUPER_MAGIC) {
        void *root = NULL;
        __u32 anon_dev = 0;
        unsigned long private_inode;

        // Btrfs stat uses the subvolume device; the superblock number can alias other subvolumes.
        if (!ssh_btrfs_offsets.enabled)
            return 0;
        private_inode = (unsigned long)inode - ssh_btrfs_offsets.vfs_inode_offset;
        if (bpf_probe_read_kernel(&root, sizeof(root),
                                  (void *)(private_inode + ssh_btrfs_offsets.root_offset)) ||
            !root || bpf_probe_read_kernel(&anon_dev, sizeof(anon_dev),
                                          (char *)root + ssh_btrfs_offsets.anon_dev_offset) ||
            !anon_dev)
            return 0;
        key.device = anon_dev;
    } else {
        key.device = BPF_CORE_READ(sb, s_dev);
    }
    return bpf_map_lookup_elem(&ssh_shells, &key);
}

// emit_ssh_command copies user memory immediately, with a final marker for loss detection.
static __noinline int emit_ssh_command(const char *text, __u32 source, __u32 type)
{
    __u32 zero = 0;
    struct ssh_session *session = current_ssh_session();
    struct ssh_command_event *event;
    __u64 id = bpf_ktime_get_boot_ns();
    __u32 offset = 0;
    if (!session || (!text && type == EVENT_SSH_COMMAND))
        return 0;
    event = bpf_map_lookup_elem(&ssh_command_scratch, &zero);
    if (!event)
        return 0;
    __builtin_memset(event, 0, __builtin_offsetof(struct ssh_command_event, data));
    fill_header(&event->header, type);
    event->session = *session;
    event->command_id = id;
    event->source = source;
    if (type == EVENT_SSH_EXEC) {
        event->flags = SSH_CHUNK_LAST;
        if (bpf_ringbuf_output(&events, event, __builtin_offsetof(struct ssh_command_event, data), 0))
            increment_stat(STAT_RINGBUF_DROPPED);
        return 0;
    }
    // 17 reads cover 64 KiB because each string read reserves a byte for NUL.
    for (__u32 index = 0; index < 17; index++) {
        if (offset > SSH_COMMAND_BYTES)
            return 0;
        __u32 remaining = SSH_COMMAND_BYTES - offset;
        __u32 size = remaining + 1;
        __u32 captured = 0;
        if (size > SSH_CHUNK_BYTES)
            size = SSH_CHUNK_BYTES;
        long copied = bpf_probe_read_user_str(event->data, size, text + offset);
        event->chunk_index = index;
        event->flags = 0;
        event->captured_bytes = 0;
        if (copied <= 0 || copied > size || copied > SSH_CHUNK_BYTES) {
            event->flags = SSH_CHUNK_LAST | SSH_CHUNK_READ_FAILED;
            increment_stat(STAT_SSH_READ_FAILED);
        } else {
            captured = (__u32)(copied - 1);
            event->captured_bytes = captured;
            offset += captured;
            if (copied < size)
                event->flags = SSH_CHUNK_LAST;
            else if (offset == SSH_COMMAND_BYTES) {
                char next = 0;
                event->flags = SSH_CHUNK_LAST;
                if (bpf_probe_read_user(&next, 1, text + offset))
                    event->flags |= SSH_CHUNK_READ_FAILED;
                else if (next) {
                    event->flags |= SSH_CHUNK_TRUNCATED;
                    increment_stat(STAT_SSH_COMMAND_TRUNCATED);
                }
            }
        }
        if (index == 0 && event->captured_bytes == 0 && !(event->flags & SSH_CHUNK_READ_FAILED))
            return 0;
        if (bpf_ringbuf_output(&events, event,
            __builtin_offsetof(struct ssh_command_event, data) + captured, 0)) {
            increment_stat(STAT_RINGBUF_DROPPED);
            return 0;
        }
        increment_stat_by(STAT_SSH_COMMAND_BYTES, event->captured_bytes);
        if (event->flags & SSH_CHUNK_LAST) {
            increment_stat(STAT_SSH_COMMAND_EMITTED);
            break;
        }
    }
    return 0;
}

// handle_ssh_process_exec confirms successful shell startup independently of the proc module.
SEC("tracepoint/sched/sched_process_exec")
int handle_ssh_process_exec(struct trace_event_raw_sched_process_exec *ctx)
{
    if (current_ssh_session()) {
        struct ssh_parser_profile *profile = ssh_shell_profile();
        emit_ssh_command(NULL, profile ? profile->source : 0, EVENT_SSH_EXEC);
        emit_ssh_control_event(EVENT_SSH_SESSION_REFRESH, bpf_get_current_pid_tgid() >> 32, 0);
    }
    return 0;
}

// handle_ssh_connection records the descriptor and kernel socket identity before sshd closes it.
SEC("uretprobe/ssh_packet_get_connection_in")
int BPF_KRETPROBE(handle_ssh_connection, int fd)
{
    struct ssh_session *session = ensure_ssh_session();
    struct task_struct *task = (void *)bpf_get_current_task();
    struct fdtable *table;
    struct file **files;
    struct file *file = NULL;
    struct socket *socket;
    struct sock *sk;
    if (!session || fd < 0)
        return 0;
    table = BPF_CORE_READ(task, files, fdt);
    if ((__u32)fd >= BPF_CORE_READ(table, max_fds))
        return 0;
    files = BPF_CORE_READ(table, fd);
    if (bpf_probe_read_kernel(&file, sizeof(file), files + fd) || !file)
        return 0;
    if ((BPF_CORE_READ(file, f_inode, i_mode) & 0170000) != 0140000)
        return 0;
    socket = BPF_CORE_READ(file, private_data);
    sk = BPF_CORE_READ(socket, sk);
    if (!sk)
        return 0;
    session->socket_inode = BPF_CORE_READ(file, f_inode, i_ino);
    session->netns = BPF_CORE_READ(sk, __sk_common.skc_net.net, ns.inum);
    session->socket_fd = fd;
    session->sshd_pid = bpf_get_current_pid_tgid() >> 32;
    return 0;
}

// handle_ssh_remote_ip copies OpenSSH's resolved numeric peer address.
SEC("uretprobe/ssh_remote_ipaddr")
int BPF_KRETPROBE(handle_ssh_remote_ip, const char *ip)
{
    struct ssh_session *session = ensure_ssh_session();
    if (session && ip)
        bpf_probe_read_user_str(session->remote_ip, sizeof(session->remote_ip), ip);
    return 0;
}

// handle_ssh_remote_port preserves the TCP peer port without parsing encrypted payloads.
SEC("uretprobe/ssh_remote_port")
int BPF_KRETPROBE(handle_ssh_remote_port, int port)
{
    struct ssh_session *session = ensure_ssh_session();
    if (session && port > 0 && port <= 65535)
        session->remote_port = port;
    return 0;
}

// handle_ssh_user reads the authenticated account from the Linux LP64 passwd ABI.
SEC("uprobe/do_setusercontext")
int BPF_KPROBE(handle_ssh_user, const void *pw)
{
    struct ssh_session *session = ensure_ssh_session();
    const char *name = NULL;
    __u32 uid = 0;
    if (!session || !pw || bpf_probe_read_user(&name, sizeof(name), pw) ||
        bpf_probe_read_user(&uid, sizeof(uid), (const char *)pw + 16))
        return 0;
    if (bpf_probe_read_user_str(session->username, sizeof(session->username), name) > 0) {
        session->login_uid = uid;
        session->have_user = 1;
    }
    return 0;
}

// handle_ssh_child marks a channel child and stages the effective remote command once.
SEC("uprobe/do_child")
int BPF_KPROBE(handle_ssh_child, void *ssh, void *s, const char *command)
{
    struct ssh_session *session = ensure_ssh_session();
    if (!session)
        return 0;
    session->session_pid = bpf_get_current_pid_tgid() >> 32;
    session->session_start_ticks = session->start_ticks;
    if (command)
        emit_ssh_command(command, 3, EVENT_SSH_COMMAND);
    return 0;
}

// ssh_parser_enter records only verified top-level parser invocations.
static __always_inline int ssh_parser_enter(struct pt_regs *ctx, __u32 source)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct ssh_input_call call = {};
    struct ssh_parser_profile *profile;
    __u64 ip = PT_REGS_IP(ctx), caller = 0, base;
    __u32 active = 0, nested = 0;

    if (!current_ssh_session())
        return 0;
    profile = ssh_shell_profile();
    if (!profile || profile->source != source || ip < profile->entry)
        return 0;
#if defined(__TARGET_ARCH_arm64)
    caller = PT_REGS_RET(ctx);
#else
    if (bpf_probe_read_user(&caller, sizeof(caller), (void *)PT_REGS_SP(ctx)))
        return 0;
#endif
    base = ip - profile->entry;
    if (caller != base + profile->caller)
        return 0;
    bpf_map_delete_elem(&ssh_input_calls, &key);
    if (bpf_probe_read_user(&nested, sizeof(nested), (void *)(base + profile->sourcelevel)) || nested)
        return 0;
    if (source == 1) {
        if (bpf_probe_read_user(&active, sizeof(active), (void *)(base + profile->interactive)) || !active)
            return 0;
    } else {
        __u8 enabled = 0;
#if defined(__TARGET_ARCH_arm64)
        // Fedora Zsh's verified call site keeps loop(toplevel, ...) in the callee-saved x22.
        if (!((struct user_pt_regs *)ctx)->regs[22])
            return 0;
#endif
        if (PT_REGS_PARM1(ctx) != 37 ||
            bpf_probe_read_user(&enabled, sizeof(enabled), (void *)(base + profile->interactive)) || !enabled)
            return 0;
    }
    call.caller = caller;
    call.result = base + profile->result;
    call.source = source;
    if (bpf_map_update_elem(&ssh_input_calls, &key, &call, BPF_ANY))
        increment_stat(STAT_SSH_PARSE_READ_FAILED);
    return 0;
}

// ssh_parser_return verifies the return site and consumes the entry before taking the snapshot.
static __always_inline bool ssh_parser_return(struct pt_regs *ctx, __u32 source, __u64 *result)
{
    __u64 key = bpf_get_current_pid_tgid();
    struct ssh_input_call *call = bpf_map_lookup_elem(&ssh_input_calls, &key);
    if (!call || call->source != source || PT_REGS_IP(ctx) != call->caller)
        return false;
    *result = call->result;
    bpf_map_delete_elem(&ssh_input_calls, &key);
    return true;
}

// ssh_parser_event prepares one immutable parser snapshot envelope for this command.
static __always_inline struct ssh_command_event *ssh_parser_event(__u32 source)
{
    __u32 zero = 0;
    struct ssh_session *session = current_ssh_session();
    struct ssh_command_event *event = bpf_map_lookup_elem(&ssh_command_scratch, &zero);
    if (!session || !event)
        return NULL;
    __builtin_memset(event, 0, __builtin_offsetof(struct ssh_command_event, data));
    fill_header(&event->header, EVENT_SSH_COMMAND);
    event->session = *session;
    event->source = source;
    event->command_id = bpf_ktime_get_boot_ns();
    return event;
}

// ssh_parser_output emits one bounded part; only a successful final part counts as a snapshot.
static __always_inline bool ssh_parser_output(struct ssh_command_event *event, __u32 size, bool last)
{
    if (size >= SSH_CHUNK_BYTES)
        return false;
    // Keep the helper's size bound explicit even when LLVM folds the caller's range checks.
    asm volatile("" : "+r"(size));
    size &= SSH_CHUNK_BYTES - 1;
    event->captured_bytes = size;
    event->flags = last ? SSH_CHUNK_LAST : 0;
    if (bpf_ringbuf_output(&events, event, __builtin_offsetof(struct ssh_command_event, data) + size, 0)) {
        increment_stat(STAT_RINGBUF_DROPPED);
        return false;
    }
    event->chunk_index++;
    increment_stat_by(STAT_SSH_COMMAND_BYTES, size);
    if (last)
        increment_stat(STAT_SSH_COMMAND_EMITTED);
    return true;
}

// LP64 Bash 5.2 parser records. These are used only after the executable build ID was verified.
struct bash_ast_command { __u32 type, flags, line, pad; __u64 redirects, value; };
struct bash_ast_redirect { __u64 next, from; __u32 rflags, flags, kind, pad; __u64 to, eof; };
struct bash_ast_task { __u64 address; __u16 parent; __u8 slot, kind; };
struct bash_ast_record { __u16 parent; __u8 slot, kind; __u32 value, extra, size; };
#define BASH_AST_LIMIT 256
#define BASH_AST_STEPS (BASH_AST_LIMIT * 5)
enum bash_ast_kind { BASH_AST_COMMAND = 1, BASH_AST_WORDS, BASH_AST_WORD, BASH_AST_REDIR, BASH_AST_TEXT, BASH_AST_CASE, BASH_AST_COND, BASH_AST_CONTINUATION };
struct bash_ast_stack { __u32 count, total, nodes; struct bash_ast_task tasks[BASH_AST_LIMIT]; };

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
    __uint(max_entries, 1);
    __type(key, __u32);
    __type(value, struct bash_ast_stack);
} ssh_ast_scratch SEC(".maps");

// Supported kernels use a helper callback to bound verifier state growth during traversal.
static long (*const ssh_bpf_loop)(__u32 count, void *callback, void *context, __u64 flags) = (void *)181;

// bash_ast_step serializes one typed node without exporting process pointers.
static __always_inline int bash_ast_step(__u32 index)
{
    __u32 zero = 0, count, total;
    struct ssh_command_event *event = bpf_map_lookup_elem(&ssh_command_scratch, &zero);
    struct bash_ast_stack *stack = bpf_map_lookup_elem(&ssh_ast_scratch, &zero);
    if (!event || !stack)
        return 1;
    count = stack->count;
    total = stack->total;
    struct bash_ast_task task;
    struct bash_ast_record record = {};
    __u64 data[5] = {};
    __u64 text = 0;
    if (!count) {
        ssh_parser_output(event, 0, true);
        return 1;
    }
    if (count > BASH_AST_LIMIT)
        goto limit;
    __u32 stack_index = --count;
    asm volatile("" : "+r"(stack_index));
    task = stack->tasks[stack_index & (BASH_AST_LIMIT - 1)];
    if (!task.address) {
        stack->count = count;
        return 0;
    }
    if (count > BASH_AST_LIMIT - 6 || stack->nodes >= BASH_AST_LIMIT - 1)
        goto limit;
    __u16 id = ++stack->nodes;
    record.parent = task.parent;
    record.slot = task.slot;
    record.kind = task.kind;
#define BASH_CHILD(address, slot, kind) do { \
    __u32 i = count++; \
    asm volatile("" : "+r"(i)); \
    stack->tasks[i & (BASH_AST_LIMIT - 1)] = (struct bash_ast_task){address, id, slot, kind}; \
} while (0)
#define BASH_READ(target, address, size) if (bpf_probe_read_user(target, size, (void *)(address))) goto bad
    switch (task.kind) {
    case BASH_AST_COMMAND: {
        struct bash_ast_command cmd;
        BASH_READ(&cmd, task.address, sizeof(cmd));
        record.value = cmd.type;
        record.extra = cmd.flags;
        BASH_CHILD(cmd.redirects, 5, BASH_AST_REDIR);
        if (!cmd.value)
            goto bad;
        switch (cmd.type) {
        case 0: case 5: // for/select
            BASH_READ(data, cmd.value, 32);
            BASH_CHILD(data[3], 3, BASH_AST_COMMAND);
            BASH_CHILD(data[2], 2, BASH_AST_WORDS);
            BASH_CHILD(data[1], 1, BASH_AST_WORD);
            break;
        case 1: // case
            BASH_READ(data, cmd.value, 24);
            BASH_CHILD(data[2], 2, BASH_AST_CASE);
            BASH_CHILD(data[1], 1, BASH_AST_WORD);
            break;
        case 2: case 8: // while/until
            BASH_READ(data, cmd.value, 24);
            BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
            BASH_CHILD(data[1], 1, BASH_AST_COMMAND);
            break;
        case 3: // if
            BASH_READ(data, cmd.value, 32);
            BASH_CHILD(data[3], 3, BASH_AST_COMMAND);
            BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
            BASH_CHILD(data[1], 1, BASH_AST_COMMAND);
            break;
        case 4: // simple
            BASH_READ(data, cmd.value, 24);
            BASH_CHILD(data[2], 2, BASH_AST_REDIR);
            BASH_CHILD(data[1], 1, BASH_AST_WORDS);
            break;
        case 6: // connection
            BASH_READ(data, cmd.value, 28);
            record.extra |= ((__u32)data[3]) << 16;
            BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
            BASH_CHILD(data[1], 1, BASH_AST_COMMAND);
            break;
        case 7: // function
            BASH_READ(data, cmd.value, 24);
            BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
            BASH_CHILD(data[1], 1, BASH_AST_WORD);
            break;
        case 9: case 13: // group/subshell
            BASH_READ(data, cmd.value, 16);
            BASH_CHILD(data[1], 1, BASH_AST_COMMAND);
            break;
        case 10: // arithmetic
            BASH_READ(data, cmd.value, 16);
            BASH_CHILD(data[1], 1, BASH_AST_WORDS);
            break;
        case 11: // conditional
            BASH_CHILD(cmd.value, 1, BASH_AST_COND);
            break;
        case 12: // arithmetic for
            BASH_READ(data, cmd.value, 40);
            BASH_CHILD(data[4], 4, BASH_AST_COMMAND);
            BASH_CHILD(data[3], 3, BASH_AST_WORDS);
            BASH_CHILD(data[2], 2, BASH_AST_WORDS);
            BASH_CHILD(data[1], 1, BASH_AST_WORDS);
            break;
        case 14: // coprocess
            BASH_READ(data, cmd.value, 24);
            BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
            BASH_CHILD(data[1], 1, BASH_AST_TEXT);
            break;
        default:
            goto unsupported;
        }
        break;
    }
    case BASH_AST_WORDS:
        BASH_READ(data, task.address, 16);
        BASH_CHILD(data[0], 2, BASH_AST_WORDS);
        BASH_CHILD(data[1], 1, BASH_AST_WORD);
        break;
    case BASH_AST_WORD:
        BASH_READ(data, task.address, 12);
        text = data[0];
        record.value = (__u32)data[1];
        if (!text)
            goto bad;
        break;
    case BASH_AST_TEXT:
    case BASH_AST_CONTINUATION:
        text = task.address;
        break;
    case BASH_AST_REDIR: {
        struct bash_ast_redirect redir;
        BASH_READ(&redir, task.address, sizeof(redir));
        if (redir.kind > 19)
            goto unsupported;
        record.value = redir.kind;
        record.extra = (__u32)redir.from;
        BASH_CHILD(redir.next, 4, BASH_AST_REDIR);
        if (redir.rflags & 1) {
            record.extra = 0xffffffff;
            BASH_CHILD(redir.from, 3, BASH_AST_WORD);
        }
        if (redir.kind == 6 || redir.kind == 7 || redir.kind == 15 || redir.kind == 16) {
            record.size = (__u32)redir.to; // descriptor-only redirects have no text payload
        } else if (redir.kind != 9) {
            BASH_CHILD(redir.to, 1, BASH_AST_WORD);
        }
        if (redir.kind == 4 || redir.kind == 8) {
            BASH_CHILD(redir.eof, 2, BASH_AST_TEXT);
        }
        break;
    }
    case BASH_AST_CASE:
        BASH_READ(data, task.address, 28);
        record.value = (__u32)data[3];
        BASH_CHILD(data[0], 3, BASH_AST_CASE);
        BASH_CHILD(data[2], 2, BASH_AST_COMMAND);
        BASH_CHILD(data[1], 1, BASH_AST_WORDS);
        break;
    case BASH_AST_COND:
        BASH_READ(data, task.address, 40);
        record.value = (__u32)data[1];
        record.extra = (__u32)data[0];
        BASH_CHILD(data[4], 3, BASH_AST_COND);
        BASH_CHILD(data[3], 2, BASH_AST_COND);
        BASH_CHILD(data[2], 1, BASH_AST_WORD);
        break;
    default:
        goto unsupported;
    }
#undef BASH_READ
#undef BASH_CHILD
    __u32 payload = 0;
    if (text) {
        long copied = bpf_probe_read_user_str(event->data + sizeof(record), 4095 - sizeof(record), (void *)text);
        if (copied <= 0)
            goto bad;
        if (copied > 4095 - sizeof(record))
            goto bad;
        payload = copied - 1;
        if (copied == 4095 - sizeof(record)) {
            char next;
            if (bpf_probe_read_user(&next, sizeof(next), (void *)(text + payload)))
                goto bad;
            if (next) {
                if (count >= BASH_AST_LIMIT)
                    goto limit;
                __u32 i = count++;
                asm volatile("" : "+r"(i));
                stack->tasks[i & (BASH_AST_LIMIT - 1)] =
                    (struct bash_ast_task){text + payload, id, 1, BASH_AST_CONTINUATION};
            }
        }
        record.size = payload;
    }
    __builtin_memcpy(event->data, &record, sizeof(record));
    __u32 size = sizeof(record) + payload;
    total += size;
    if (total > SSH_COMMAND_BYTES)
        goto limit;
    if (!ssh_parser_output(event, size, false))
        return 1;
    stack->count = count;
    stack->total = total;
    if (index == BASH_AST_STEPS - 1)
        goto limit;
    return 0;
limit:
    increment_stat(STAT_SSH_PARSE_LIMIT);
    return 1;
bad:
    increment_stat(STAT_SSH_PARSE_READ_FAILED);
    return 1;
unsupported:
    increment_stat(STAT_SSH_PARSE_UNSUPPORTED);
    return 1;
}

// bash_ast_loop_callback adapts the walker to the kernel helper's callback ABI.
static long bash_ast_loop_callback(__u32 index, void *opaque)
{
    return bash_ast_step(index);
}

// bash_ast_bounded_step has global BTF linkage so the verifier checks it separately from the loop.
__noinline int bash_ast_bounded_step(__u32 index)
{
    return bash_ast_step(index);
}

// bash_ast_begin initializes the event and task stack shared by both walkers.
static __always_inline bool bash_ast_begin(__u64 root)
{
    __u32 zero = 0;
    struct ssh_command_event *event = ssh_parser_event(1);
    struct bash_ast_stack *stack = bpf_map_lookup_elem(&ssh_ast_scratch, &zero);
    if (!event || !stack || !root)
        return false;
    stack->tasks[0] = (struct bash_ast_task){root, 0, 0, BASH_AST_COMMAND};
    stack->count = 1;
    stack->total = 0;
    stack->nodes = 0;
    return true;
}

// bash_ast_capture snapshots the command tree synchronously using the kernel loop helper.
static __noinline int bash_ast_capture(__u64 root)
{
    if (bash_ast_begin(root) && ssh_bpf_loop(BASH_AST_STEPS, bash_ast_loop_callback, NULL, 0) < 0)
        increment_stat(STAT_SSH_PARSE_READ_FAILED);
    return 0;
}

// bash_ast_capture_bounded snapshots the same tree on kernels without the loop helper.
static __noinline int bash_ast_capture_bounded(__u64 root)
{
    if (!bash_ast_begin(root))
        return 0;
#pragma clang loop unroll(disable)
    for (__u32 i = 0; i < BASH_AST_STEPS; i++) {
        if (bash_ast_bounded_step(i))
            break;
    }
    return 0;
}

// zsh_ast_capture copies the Eprog code and string table (not its pattern-cache pointers).
static __noinline int zsh_ast_capture(__u64 address)
{
    struct { __s32 flags, len, npats, nref; __u64 pats, code, strings; } prog;
    struct ssh_command_event *event;
    __u32 code_bytes, total, first_word, offset = 0;
    __u64 length;

    if (bpf_probe_read_user(&prog, sizeof(prog), (void *)address))
        goto bad;
    if (prog.flags != 2 || prog.len < 4 || prog.npats < 0 ||
        prog.npats > prog.len / 8 || prog.code < prog.pats ||
        prog.code - prog.pats != (__u64)prog.npats * 8 || prog.strings < prog.code)
        goto bad;
    length = (__u64)prog.len - (__u64)prog.npats * 8;
    if (length > SSH_COMMAND_BYTES - 4) {
        increment_stat(STAT_SSH_PARSE_LIMIT);
        return 0;
    }
    if (prog.strings - prog.code > length || prog.strings - prog.code < 4 ||
        (prog.strings - prog.code) % 4)
        goto bad;
    if (bpf_probe_read_user(&first_word, sizeof(first_word), (void *)prog.code))
        goto bad;
    if (!first_word)
        return 0;
    event = ssh_parser_event(2);
    if (!event)
        return 0;
    code_bytes = prog.strings - prog.code;
    total = length;
    for (__u32 i = 0; i < 17; i++) {
        if (offset >= total)
            break;
        __u32 left = total - offset;
        __u32 size = left > 4091 ? 4091 : left;
        if (bpf_probe_read_user(event->data + 4, size, (void *)(prog.code + offset)))
            goto bad;
        // Prefix every chunk with the code size; userspace strips repeated prefixes.
        __builtin_memcpy(event->data, &code_bytes, sizeof(code_bytes));
        offset += size;
        if (!ssh_parser_output(event, size + 4, offset == total))
            break;
    }
    return 0;
bad:
    increment_stat(STAT_SSH_PARSE_READ_FAILED);
    return 0;
}

// Bash's successful return exposes a COMMAND pointer in global_command.
SEC("uprobe/read_command")
int handle_bash_parse_enter(struct pt_regs *ctx) { return ssh_parser_enter(ctx, 1); }

// bash_parsed_command reads the root pointer only for a successful top-level parse.
static __always_inline __u64 bash_parsed_command(struct pt_regs *ctx)
{
    __u64 slot = 0, command = 0;
    if (!ssh_parser_return(ctx, 1, &slot) || (__s32)PT_REGS_RC(ctx) != 0)
        return 0;
    if (bpf_probe_read_user(&command, sizeof(command), (void *)slot)) {
        increment_stat(STAT_SSH_PARSE_READ_FAILED);
        return 0;
    }
    return command;
}

// handle_bash_parse_return snapshots a successful parse using the kernel loop helper.
SEC("uretprobe/read_command")
int handle_bash_parse_return(struct pt_regs *ctx)
{
    __u64 command = bash_parsed_command(ctx);
    return command ? bash_ast_capture(command) : 0;
}

// handle_bash_parse_return_bounded uses a verifier-bounded loop at the same return site.
SEC("uretprobe/read_command")
int handle_bash_parse_return_bounded(struct pt_regs *ctx)
{
    __u64 command = bash_parsed_command(ctx);
    return command ? bash_ast_capture_bounded(command) : 0;
}

// Zsh returns a pointer to the complete parsed Eprog; errors return NULL or set errflag.
SEC("uprobe/parse_event")
int handle_zsh_parse_enter(struct pt_regs *ctx) { return ssh_parser_enter(ctx, 2); }

SEC("uretprobe/parse_event")
int handle_zsh_parse_return(struct pt_regs *ctx)
{
    __u64 slot = 0, program = PT_REGS_RC(ctx);
    __u32 err = 0;
    if (!ssh_parser_return(ctx, 2, &slot) || !program)
        return 0;
    if (bpf_probe_read_user(&err, sizeof(err), (void *)slot)) {
        increment_stat(STAT_SSH_PARSE_READ_FAILED);
        return 0;
    }
    return err ? 0 : zsh_ast_capture(program);
}

// backends only need the returned socket and therefore share this exact event implementation.
static __always_inline int emit_inet_csk_accept(struct sock *accepted_sk)
{
    struct network_event *event;
    struct in6_addr local_v6 = {};
    struct in6_addr remote_v6 = {};
    __be32 local_v4;
    __be32 remote_v4;
    __u64 pid_tgid;
    __u32 tgid;
    __u16 family;
    __u16 protocol;
    if (!module_enabled(MODULE_NETWORK))
        return 0;
    if (!accepted_sk)
        return 0;
    pid_tgid = bpf_get_current_pid_tgid();
    tgid = (__u32)(pid_tgid >> 32);
    if (!pid_allowed(tgid)) {
        increment_stat(STAT_FILTERED);
        return 0;
    }
    protocol = BPF_CORE_READ(accepted_sk, sk_protocol);
    family = BPF_CORE_READ(accepted_sk, __sk_common.skc_family);
    if (protocol != IPPROTO_TCP_VALUE || (family != AF_INET_VALUE && family != AF_INET6_VALUE))
        return 0;
    event = reserve_ring_event(sizeof(*event));
    if (!event)
        return 0;
    __builtin_memset(event, 0, sizeof(*event));
    fill_header(&event->header, EVENT_INET_CSK_ACCEPT);
    event->family = family;
    event->local_port = BPF_CORE_READ(accepted_sk, __sk_common.skc_num);
    event->remote_port = bpf_ntohs(BPF_CORE_READ(accepted_sk, __sk_common.skc_dport));
    if (family == AF_INET_VALUE) {
        local_v4 = BPF_CORE_READ(accepted_sk, __sk_common.skc_rcv_saddr);
        remote_v4 = BPF_CORE_READ(accepted_sk, __sk_common.skc_daddr);
        __builtin_memcpy(event->local_addr, &local_v4, sizeof(local_v4));
        __builtin_memcpy(event->remote_addr, &remote_v4, sizeof(remote_v4));
    } else {
        BPF_CORE_READ_INTO(&local_v6, accepted_sk, __sk_common.skc_v6_rcv_saddr);
        BPF_CORE_READ_INTO(&remote_v6, accepted_sk, __sk_common.skc_v6_daddr);
        __builtin_memcpy(event->local_addr, &local_v6, sizeof(local_v6));
        __builtin_memcpy(event->remote_addr, &remote_v6, sizeof(remote_v6));
    }
    bpf_ringbuf_submit(event, 0);
    increment_stat(STAT_INET_CSK_ACCEPT_EMITTED);
    return 0;
}

// Linux 6.10+ inet_csk_accept(struct sock *, struct proto_accept_arg *).
SEC("fexit/inet_csk_accept")
int BPF_PROG(handle_inet_csk_accept_v2, struct sock *listen_sk,
             struct proto_accept_arg *arg, struct sock *accepted_sk)
{
    return emit_inet_csk_accept(accepted_sk);
}

// Linux 5.10-6.9 inet_csk_accept(struct sock *, int, int *, bool).
SEC("fexit/inet_csk_accept")
int BPF_PROG(handle_inet_csk_accept_v4, struct sock *listen_sk, int flags,
             int *error, bool kern, struct sock *accepted_sk)
{
    return emit_inet_csk_accept(accepted_sk);
}

// The kretprobe fallback works on architectures without BPF trampolines because the return value
// remains struct sock * across both kernel ABIs. Its PT_REGS layout is compiled per architecture.
SEC("kretprobe/inet_csk_accept")
int BPF_KRETPROBE(handle_inet_csk_accept_kretprobe, struct sock *accepted_sk)
{
    return emit_inet_csk_accept(accepted_sk);
}
