# node_exporter eBPF 安全审计采集器

`security_audit` 是集成在 `node_exporter` 中的可选只读 eBPF 安全审计模块。它采集进程
生命周期、成功执行命令的有界参数、文件活动、信号操作、本机应用接受的入站
IPv4/IPv6 TCP 连接，以及显式启用后的 SSH 输入命令，并将每个事件输出为一行 JSON。它不阻断、修改或转发进程、文件与
网络流量，也不把审计事件转换为 Prometheus 指标。

## 项目定位和集成历史

该仓库基于 Node Exporter 1.6.1 master 改造为可供 OneAgent 引用的 Go 模块，模块路径为
`github.com/chaolihf/node_exporter`。主要集成调整包括：

1. 将 OneAgent 原 `pkg` 下除 `NodeExportPlugins.go` 外的相关能力加入 `collector`。
2. 将 `node_exporter.go` 的包名改为 `node_exporter_main`，并将 `main` 改为可调用的 `Main`。
3. 同步调整 `node_exporter_test.go` 的包名。
4. 按 2024 年 1 月 10 日版本调整默认参数、超时和服务入口。

改为 Go 模块的目的是让 OneAgent 等其他项目能够直接引用和集成 node_exporter。历史部署
通过 `http://localhost:9999/OneAgentMetrics` 访问指标；独立测试入口默认监听 `:9100`，也可
通过 `--web.listen-address` 指定地址。

升级记录：

- 2023-12-03：升级 gopsutils，修复主机进程过多时进程信息采集导致 CPU 使用率异常升高的问题。
- 2024-01-10：调整默认参数，增加超时设置，移除默认页面以降低慢 HTTP 拒绝服务风险，并将
  默认指标路径改为 `/OneAgentMetrics`。
- 2025-05-01：通过 DCMI 接口集成 GPU、NPU 指标。NPU DCMI 参考
  [华为 DCMI 接口文档](https://support.huawei.com/enterprise/zh/doc/EDOC1100288472/8e7776d1)。

## 采集模块和事件

五个逻辑模块共享同一套 CO-RE 对象、RingBuffer 和 PID 范围，不会重复加载基础设施：

| 模块 | 事件 | 说明 |
| --- | --- | --- |
| `proc` | `process_fork`、`process_exec`、`process_exit` | 采集进程组首领的创建、成功 exec 和退出；普通线程 clone 不输出 fork 事件。exec 的 argv 最多 64 项、单项 8192 字节、总计 16384 字节（含各参数末尾的 NUL）。 |
| `file` | `file_open`、`file_read`、`file_write`、`file_close`、`file_unlink`、`directory_remove` | 采集文件打开、实际成功读写、关闭、删除和目录删除结果，不读取文件内容或用户缓冲区。 |
| `network` | `inet_csk_accept` | 采集本机 TCP 服务接受的入站 IPv4/IPv6 连接；首版不采集主动出站连接。 |
| `ops` | `signal_send` | 采集 `kill`、`tkill`、`tgkill` 和 `pidfd_send_signal` 的实际调用结果。 |
| `ssh` | `ssh_command` | 默认关闭。通过 Bash `read_command`、Zsh `parse_event` 快照已解析的顶层命令，通过 OpenSSH 执行链采集非交互远程命令；关联连接标识、登录用户、TCP 对端和 socket FD。 |

普通事件的 `receivetime` 是 Go 用户态从 RingBuffer 收到事件时记录的时间。文件聚合记录
沿用窗口结束时间作为 `receivetime`，并提供 `window_start`、`window_end`。JSONL 时间字段使用
采集进程的本地时区，以 RFC 3339 格式保留时区偏移，例如 `2026-11-20T14:54:55+08:00`。

## 事件流

```text
进程 fork/exec/exit
  -> sched raw tracepoint/tracepoint
  -> PID 白名单与后代传播
  -> RingBuffer
  -> JSONL

远端连接本机 TCP 监听端口
  -> inet_csk_accept 返回 accepted socket
  -> 按能力选择两参数 fexit、四参数 fexit 或 kretprobe
  -> 读取进程、本地地址和远端地址
  -> PID 白名单
  -> RingBuffer
  -> event_type=inet_csk_accept

execve/execveat 进入 -> 暂存有界 argv -> sched_process_exec 成功 -> process_exec(argv)

openat/openat2/close/unlink/kill 系统调用进入
  -> 暂存调用参数并按需由 VFS 补充文件身份
  -> 系统调用退出时获取 success/errno
  -> RingBuffer -> JSONL

vfs_read/write、vfs_iter_read/write、vfs_readv/writev 进入
  -> 暂存 struct file 和请求字节
  -> fexit 或 kretprobe 返回值大于 0
  -> file_read/file_write
  -> raw 逐次入 RingBuffer，或 aggregate 在内核按窗口合并后入 RingBuffer

sshd/sshd-session 二进制及共享库自动发现
  -> uretprobe: ssh_packet_get_connection_in / ssh_remote_ipaddr / ssh_remote_port
  -> uprobe: do_setusercontext / do_child
  -> 连接上下文按进程启动时间校验，fork/exec 继承；无 PTY 会话同样关联
  -> Bash read_command / Zsh parse_event 返回时复制完整解析结构
  -> 非交互命令等待 sched_process_exec 确认成功启动 shell
  -> 解析快照按有序分块重组并渲染 -> ssh_command JSONL
```

## 运行环境和内核兼容

运行时要求：

- Linux 5.10 或更高版本。
- amd64 或 arm64 架构。
- 内核提供可读取的 BTF，通常位于 `/sys/kernel/btf/vmlinux`，或执行 `uname -r` 命令查看系统内核版本。
- 使用 root 或具备等价 BPF 加载、程序挂载、memlock 调整及目标进程访问权限的账号。
- 启用 `ssh` 时，需要 uprobe/uretprobe、目标进程和二进制读取权限；tracefs 必须挂载在 `/sys/kernel/tracing` 或 `/sys/kernel/debug/tracing`，并可读取所需事件 ID。

上线前可执行以下检查：

```bash
uname -r
uname -m
test -r /sys/kernel/btf/vmlinux && echo "BTF OK" || echo "BTF MISSING"
```

模块启动时依次校验参数、版本和架构、内核 BTF、fentry 实际加载/挂载能力、后端选择，最后
加载和挂载正式对象。不能只根据 `uname` 判断 trampoline 能力，因为发行版可能回移内核能力
或修改内核配置。

`ssh` 在正式加载前进行独立预检。下表中的上游最低版本均低于项目统一的 Linux 5.10 基线，
但仍逐项探测，以识别发行版裁剪、内核配置和容器挂载差异：

| SSH 能力或挂载点 | 上游最低版本 | 启动前校验 |
| --- | --- | --- |
| uprobe/uretprobe（Kprobe 程序类型） | 3.5 起，仍须运行时检查权限及挂载 | `features.HaveProgramType(Kprobe)`；实际挂载验证 |
| tracepoint 程序类型 | 4.7 | `features.HaveProgramType(TracePoint)` |
| raw tracepoint 程序类型 | 4.17 | `features.HaveProgramType(RawTracepoint)` |
| `bpf_probe_read_user` | 5.5 | tracepoint helper 探测 |
| RingBuffer 与 `bpf_ringbuf_output` | 5.8 | map/helper 探测 |
| `sched/sched_process_exec` | 2.6.35 | tracefs 事件 ID 文件校验 |
| `sched/sched_process_fork`、`sched/sched_process_exit` | 2.6.35 | tracefs 事件 ID 文件校验 |

因此该实现仍统一要求 Linux 5.10+BTF，不因 SSH 模块降低全局基线。

启用 `network` 时兼容以下两种 `inet_csk_accept` BTF ABI：

```c
/* Linux 6.10+ */
struct sock *inet_csk_accept(struct sock *sk, struct proto_accept_arg *arg);

/* Linux 5.10-6.9 */
struct sock *inet_csk_accept(struct sock *sk, int flags, int *err, bool kern);
```

trampoline 可用时，网络模块按 BTF 参数数量选择对应 fexit；文件模块使用 fentry/fexit 和
`bpf_d_path` 获取高精度路径。trampoline 不可用或目标函数签名不兼容时：

- 网络模块回退到 `kretprobe/inet_csk_accept`，只依赖稳定的 `struct sock *` 返回值。
- 文件模块回退到 kprobe/kretprobe，保留 fd、device、inode 和字节数；无法安全解析完整
  路径时输出 `path_resolved=false`，不会猜测绝对路径。

只加载已启用模块最终选中的 BPF 程序。SSH 预检、加载、会话初始化或挂载失败时，会回滚本次
尝试、输出 `module=ssh status=disabled` 启动日志，并在还选择了其他模块时去掉 `ssh` 后重试；
`proc`、`file`、`network`、`ops` 继续运行。如果配置中只选择了 `ssh`，则 eBPF collector
启动失败，但不会退出 node_exporter 或 OneAgent。其他必要程序整体失败时保持原有行为：停止
eBPF 后台任务且不影响其他 collector。后续抓取会返回以下健康状态，当前版本不会自动重试：

```text
node_scrape_collector_success{collector="ebpf"} 0
```

## 启动参数

eBPF collector 默认关闭，通过以下参数启用：

```bash
--collector.ebpf
```

所有辅助参数按原始字符串注册，只有启用 `--collector.ebpf` 后才会解析、校验和生效。关闭时，
即使辅助参数无效，也不影响 OneAgent 启动。

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--collector.ebpf.pids` | `""` | 逗号分隔的根 TGID；空值表示全量采集。启动时加入现有子孙进程，后续 fork 自动传播。 |
| `--collector.ebpf.modules` | `proc,file,network,ops` | 启用的模块，可选 `proc,file,network,ops,ssh`；`ssh` 涉及终端内容，必须显式加入。未知模块或空列表会在启用 eBPF 后校验失败。 |
| `--collector.ebpf.output` | `-` | JSONL 输出路径模板。`-` 表示 stdout。文件输出会增加本地日期和数字分片，例如 `security-audit-2026-09-17-01.jsonl`，并强制设置为 `0644`。 |
| `--collector.ebpf.output-max-size` | `1GB` | 单个 JSONL 分片的最大容量，使用二进制换算；支持 `512MB`、`2GB`、`1GiB` 等格式。达到阈值或跨日时切换分片。 |
| `--collector.ebpf.output-retention-days` | `3` | 文件输出保留天数，填写正整数，包含当天。 |
| `--collector.ebpf.ringbuf-size` | `16MB` | 全模块共享事件 RingBuffer 的数据区容量，使用二进制换算；支持 `64MB`、`128MiB` 等格式。容量须为系统页大小的整数倍、2 的幂，范围为一个系统页至 `2GB`。 |
| `--collector.ebpf.stats-interval` | `10s` | 内核统计输出周期；`0` 关闭周期统计，负数无效。 |
| `--collector.ebpf.file-rw-mode` | `raw` | `raw` 逐次输出成功读写；`aggregate` 在内核按窗口聚合后入 RingBuffer。 |
| `--collector.ebpf.file-rw-aggregate-interval` | `1s` | 聚合窗口，只接受 `1s`、`5s`、`10s`、`30s`、`60s`；raw 模式下不生效。 |

也可以通过根目录的 `config.json` 启用并配置 eBPF collector：

```json
"ebpf": {
  "enable": true,
  "pids": "",
  "modules": "proc,file,network,ops",
  "output": "",
  "outputMaxSize": "1GB",
  "outputRetentionDays": 3,
  "ringbufSize": "64MB",
  "statsInterval": "10s",
  "fileRWMode": "raw",
  "fileRWAggregateInterval": "1s"
}
```

`enable` 必须是布尔值。`enable=true` 时，整个 `ebpf` 配置段优先于命令行参数；除 `output`
按下述文件规则处理外，未填写的辅助字段使用表中的内置默认值，不混用命令行辅助参数。配置段
不存在或 `enable=false` 时，仍按原有命令行参数决定是否启用。

config 模式下，`output` 缺失、为 `null`、空字符串或仅包含空白字符时，默认在进程当前工作
目录使用 `ebpf-collector.log` 模板，实际文件名例如
`ebpf-collector-2026-09-23-01.log`。显式设置 `"output":"-"` 仍输出到 stdout；显式文件
路径的目录不存在或不可写时会按启动失败处理，不会静默改写到当前目录。

`outputRetentionDays` 按分片文件名中的本地日期计算。省略或设为 `null` 时默认保留当天
和前两天。例如 11 月 23 日会清理 11 月 20 日及更早的分片。该配置仅在文件输出时生效。

`ringbufSize` 在 `config.json` 的 `ebpf` 段配置，启动时覆盖 BPF map 的容量。缺失或空值使用
`16MB`，仓库配置示例为 `64MB`，对应 64 MiB（67,108,864 字节）。可根据内存预算设置为
`128MB` 或 `256MB`。修改后重启生效，启动日志中的 `ringbuf_size_bytes` 显示实际创建的容量。
容量非法或受内存、memlock/cgroup 限制而无法创建 map 时，会进入现有 eBPF 启动失败处理。
扩容增加突发事件的缓冲余量；持续产生事件的速度超过消费速度时，仍需处理采集器自身事件、
生产速率和消费吞吐。运行后通过 `ringbuf_dropped` 与 `parse_transport_loss` 的新增值检查效果。

### Bash/zsh 自动解析与自检报告

启用 `ssh` 后，程序从 `PATH`、标准安装路径及 `/proc/<pid>/exe` 发现实际 shell，固定目标
inode，优先自动获取内部地址。运行时只读本地 ELF、符号表、DWARF，以及 build ID 匹配的
独立调试文件，不联网、不执行被检查的 shell，也不要求安装 GDB、readelf 或 objdump。

独立调试文件按 `/usr/lib/debug/.build-id/xx/yyyy.debug`、`.gnu_debuglink` 对应位置查找；
进程根目录下的对应位置也会检查。自动结果必须包含全部字段，并通过内部结构、枚举、调用
位置和 ELF 段范围校验。两种架构均解析真实指令边界，调用位置无法唯一确定时失败。
Zsh 的 `interactiveOption` 必须取得 `opts` 和 `INTERACTIVE` 下标；ARM64 还需证明调用处
的 `toplevel` 参数位于现有探针要求的 x22。不能根据版本号猜测这些信息。

选择顺序固定为：**完整自动结果 → 精确匹配的离线 profile → 该构建不挂载探针**。不会混合
两个来源的字段。离线库缺失或损坏会记录日志，不阻断成功的自动解析；OpenSSH 保持原有
符号/配置解析流程。解析结果按 inode 和调试文件状态缓存，失败项最多每 60 秒重试一次；
发现新构建时重新检查。

报告保存在 `ebpf.output` 的父目录，文件名为 `ssh_profile_autocheck.txt`。例如输出模板为
`./logs/ebpf_collector.log`，报告为 `./logs/ssh_profile_autocheck.txt`；输出为 `-` 时使用
当前工作目录。报告在启动及结果变化时原子替换，写入失败记录日志，继续审计。不会写回配置。
报告与配置的输出路径冲突时拒绝写报告，避免覆盖。

文件内容是格式化 JSON，主要字段如下：

```json
{
  "checks": [{
    "checkedAt": "2026-11-12T00:00:00Z",
    "path": "/usr/bin/bash",
    "programType": "bash",
    "arch": "arm64",
    "buildId": "<实际完整build ID>",
    "debugSources": ["/usr/lib/debug/.build-id/xx/yyyy.debug"],
    "autoStatus": "failed",
    "autoError": "<具体失败原因>",
    "selectedSource": "offline",
    "profile": {"programType": "bash", "offsets": {"readCommand": "<实际地址>"}}
  }],
  "sshProfiles": []
}
```

上例为字段示意；实际 `profile` 是完整可用条目，`sshProfiles` 数组收集已选用条目，可复制
到离线库。`selectedSource` 为 `automatic`、`offline` 或 `unavailable`。不能把报告中的
自动成功等同于新发行版的完整功能验收；发布离线项仍需真实命令采集验证。

常见失败包括缺少 DWARF、变量位置不可解释、多个直接调用、内部类型变化、无法证实选项
下标或寄存器位置。部分发行版使用 DWZ 补充调试信息；当前解析器无法解析其补充类型引用
时会失败并尝试离线项，不会生成猜测值。安装与目标 build ID 匹配的本地调试包后可自动重试。

### 官方文件维护与离线补库

维护时编译独立工具，运行服务器不需要此工具：

```bash
go build -o ssh-profile ./cmd/ssh_profile
./ssh-profile --binary /bin/bash --program-type bash \
  --debug-file /path/to/matching.debug --output bash-candidate.json
```

`--debug-file` 可省略，省略后使用运行时相同的本地搜索流程。可选 `--source-dir` 会记录
官方源码目录内相关头文件/源码的 SHA-256，供维护核查；不会用未经证实的源码地址或常量
补齐缺失 DWARF。工具成功退出 0，无法自动生成完整条目退出 2，并保留 JSON 诊断。

维护脚本要求 Python 3、`ar`、`bsdtar`；遇到 zstd 元数据还需 `zstd`。只下载和解包，不安装
到主机。以下命令从发行版官方 HTTPS 源获取首批矩阵的软件包和匹配调试文件：

```bash
python3 collector/security_audit/scripts/update_ssh_profiles.py \
  --fetch-matrix --tool ./ssh-profile --cache-dir /tmp/ssh-profile-official
# 限定一次更新的范围，不删除其他矩阵记录：
python3 collector/security_audit/scripts/update_ssh_profiles.py \
  --fetch-matrix --tool ./ssh-profile --cache-dir /tmp/ssh-profile-official \
  --only Debian:12:arm64
```

脚本保留准确包版本、官方 URL、包和元数据 SHA-256、build ID、解析结果与功能验证状态，写入
`ssh_profile_sources.json`；大文件及候选报告只放在指定缓存目录，不随程序发布。
源码自行编译所得地址不能代替发行版二进制地址。官方文件不可获取时记录缺口，不引入第三方
文件或 `UNRESOLVED` profile。

从服务器官方源下载的包也可离线检查。准备 `origin.json`，包含 `distro`、`release`、`arch`、
`programType`、`packageVersion`，以及 `binaryPackage` 和可选 `debugFile` 对象；两个对象
均包含官方 `url` 和文件 `sha256`，格式参见来源清单：

```bash
python3 collector/security_audit/scripts/update_ssh_profiles.py \
  --inspect-package /path/to/bash.rpm --origin-json origin.json \
  --debug-file /path/to/extracted-matching.debug \
  --tool ./ssh-profile --cache-dir /tmp/ssh-profile-official
```

下载或静态解析成功不会直接发布。必须在隔离、具有 BPF 权限的 Linux 环境运行实际探针
验收；容器需要与内核一致的 PID 视图（如 `--pid=host`），被探测 ELF 应复制到容器本地
文件系统，避免某些宿主机共享挂载不支持 uprobes。下面环境变量只用于测试：

```bash
SECURITY_AUDIT_TEST_BPF=1 \
SSH_AUDIT_PROFILE_CANDIDATE=/tmp/ssh-profile-official/Debian-12-arm64-bash.json \
SSH_AUDIT_SHELL_BINARY=/path/to/the/exact/bash \
SSH_AUDIT_VERIFICATION_OUTPUT=/tmp/bash-verification.json \
go test ./collector/security_audit -run '^TestSSHOfficialProfileLive$' -v
```

测试通过真实 shell 进程、真实 uprobes 和两条隔离的模拟 SSH session 验证普通命令、别名、
内置命令、连续相同命令、多行输入和会话分离；Bash 同时检查自动及 bounded 策略。这里
不覆盖 SSH 登录、网络元数据关联的端到端测试。所有场景通过后才输出与候选 SHA-256、
build ID、架构绑定的验证记录。随后发布：

```bash
python3 collector/security_audit/scripts/update_ssh_profiles.py \
  --import-profile /tmp/ssh-profile-official/Debian-12-arm64-bash.json \
  --verification-report /tmp/bash-verification.json
```

已有相同条目去重；相同 build ID 内容冲突会拒绝导入。发布库只保存 profile，验证记录与
官方来源清单独立保存。当前矩阵及明确缺口见 `ssh_profile_sources.json`，验收证据见
`profile_verification/`。CTyunOS 官方端点当前无法取得所需包，不使用其他发行版地址替代。

### SSH 构建适配文件 ebpfConfig.json

启用 `ssh` 模块后，程序在**当前工作目录**读取独立的 `ebpfConfig.json`。将它与
`config.json` 一起部署。`config.json` 的 `ebpf` 段负责启用模块和设置运行参数，
`ebpfConfig.json` 的 `sshProfiles` 数组负责提供自动解析失败时的离线构建地址。配置在启动时加载，
修改后重启生效。

仓库中的 `ebpfConfig.json` 已包含原有 Fedora 42 ARM64 Bash 5.2.37 和 Zsh 5.9 的适配项。
下面是其中的 Bash 配置，可以在同一数组中继续添加其他已核实的构建：

```json
{
  "sshProfiles": [
    {
      "programType": "bash",
      "arch": "arm64",
      "buildId": "11dc8cd87b01714abd2e9d9a2462641f20d5df9b",
      "parserAbi": "bash_lp64_v1",
      "addressType": "elf_vaddr",
      "offsets": {
        "readCommand": "0x2dc80",
        "readerLoopReturn": "0x2df34",
        "interactiveShell": "0x1689a4",
        "sourceLevel": "0x1694d0",
        "globalCommand": "0x168c30"
      }
    }
  ]
}
```

| 字段 | 含义 |
| --- | --- |
| `programType` | 支持 `bash`、`zsh`、`sshd`。`sshd-session` 的配置也使用 `sshd`，按其自己的 Build ID 匹配。 |
| `arch` | `arm64` 或 `amd64`，与 ELF 架构精确匹配。 |
| `buildId` | `readelf -n` 输出的 GNU Build ID，填写完整十六进制字符串。程序统一按小写匹配。 |
| `parserAbi` | 已核实的函数调用约定和结构布局，分别为 `bash_lp64_v1`、`zsh_lp64_v1`、`openssh_lp64_v1`。 |
| `addressType` | 首版支持 `elf_vaddr`，表示 ELF 链接虚拟地址。 |
| `offsets` | 字段值必须是非零、以 `0x` 开头的十六进制字符串。 |

`programType + arch + buildId` 必须唯一。Bash/Zsh 每项需要填写下表的全部地址。
OpenSSH 可以只填写部分函数地址，其余函数继续从目标文件及本地匹配的调试符号解析。

| 程序 | offsets 字段 | 所需地址及用途 |
| --- | --- | --- |
| Bash | `readCommand` | `read_command` 函数入口，用于进入和返回探针。 |
| Bash | `readerLoopReturn` | `reader_loop` 调用顶层 `read_command` 后的下一条指令，用于识别顶层解析调用。 |
| Bash | `interactiveShell` | `interactive_shell` 变量地址，运行时读取交互标志。 |
| Bash | `sourceLevel` | `sourcelevel` 变量地址，运行时读取嵌套层级。 |
| Bash | `globalCommand` | 保存 `COMMAND *` 的 `global_command` 变量地址。 |
| Zsh | `parseEvent` | `parse_event` 函数入口。 |
| Zsh | `loopReturn` | `loop` 调用顶层 `parse_event` 后的下一条指令。 |
| Zsh | `interactiveOption` | `opts[INTERACTIVE]` 对应字节的地址，需要核实该构建的选项下标。 |
| Zsh | `sourceLevel` | `sourcelevel` 变量地址。 |
| Zsh | `errFlag` | `errflag` 变量地址。 |
| OpenSSH | `doChild` | `do_child` 函数入口，用于采集非交互远程命令。 |
| OpenSSH | `sshPacketGetConnectionIn` | `ssh_packet_get_connection_in` 函数入口，用于取得连接描述符。 |
| OpenSSH | `sshRemoteIpaddr` | `ssh_remote_ipaddr` 函数入口，用于取得远端 IP。 |
| OpenSSH | `sshRemotePort` | `ssh_remote_port` 函数入口，用于取得远端端口。 |
| OpenSSH | `doSetusercontext` | `do_setusercontext` 函数入口，用于取得登录账号。 |

OpenSSH 条目的模板如下。将尖括号中的内容替换为目标文件的实际值，再加入 `sshProfiles`。
若配置全部五个函数地址，即可在缺少 ELF 函数符号时按地址挂载对应探针。

```json
{
  "programType": "sshd",
  "arch": "arm64",
  "buildId": "<目标文件的完整GNU_Build_ID>",
  "parserAbi": "openssh_lp64_v1",
  "addressType": "elf_vaddr",
  "offsets": {
    "doChild": "<0x函数地址>",
    "sshPacketGetConnectionIn": "<0x函数地址>",
    "sshRemoteIpaddr": "<0x函数地址>",
    "sshRemotePort": "<0x函数地址>",
    "doSetusercontext": "<0x函数地址>"
  }
}
```

`elf_vaddr` 直接填写从目标 ELF/匹配调试文件取得的地址。挂载时按可执行 `PT_LOAD` 段转换：

```text
uprobe 文件偏移 = ELF 虚拟地址 - 段 p_vaddr + 段 p_offset
运行时变量地址 = ELF 加载偏移 + 配置的 ELF 虚拟地址
```

变量字段填写变量的存储地址。例如 `globalCommand` 指向保存根节点指针的位置。函数和返回
地址需要位于文件支持的可执行段，变量的完整读取范围需要位于可读内存段，支持 BSS。
运行时根据探针入口计算 ELF 加载偏移，可用于 PIE/ASLR 和普通 ELF 可执行文件。

选择 `parserAbi` 前需要核实目标构建的内部布局。`bash_lp64_v1` 使用当前采集器的 LP64
COMMAND、WORD、REDIRECT 等结构及命令类型枚举；`zsh_lp64_v1` 使用当前 Eprog/wordcode
布局、顶层解析参数和 ARM64 调用寄存器约定；`openssh_lp64_v1` 使用现有 OpenSSH 探针的
函数参数及 LP64 passwd 布局。配置地址通过范围校验后，仍需在对应构建上进行功能验证。
结构或调用约定发生变化时，需要增加相应 ABI 实现。

未启用 `ssh` 时不读取该文件。文件缺失时记录 `status=missing`；Bash/Zsh 优先自动解析，
失败后才查离线条目，均不可用时记录原因。OpenSSH 继续尝试符号解析。离线文件内容或字段错误
会记录 `SSH offline profiles unavailable`，成功的自动解析不受影响。

缺少本地调试信息的离线部署应一并部署 `ebpfConfig.json`；已验证的构建地址保存在该文件中。
配置匹配成功后日志记录 `SSH profile matched`，实际探针组成功挂载后记录 `status="attached"`。
匹配失败、地址校验失败或缺少函数定位信息时，相应目标/探针组会给出具体原因。

### 在服务器收集 sshProfiles 所需资料

使用仓库脚本 `collector/security_audit/scripts/collect_ssh_profile_info.sh`。脚本需要 POSIX sh
及 GNU binutils 的 `readelf`、`objdump`。默认执行只读检查并在 stdout 输出
`{"sshProfiles":[...]}` 格式的 JSON 草稿，可复制条目到 `ebpfConfig.json`。
诊断提示写入 stderr，保存 JSON 时应分别保存两个输出流：

```bash
sh collector/security_audit/scripts/collect_ssh_profile_info.sh \
  > /tmp/ebpfConfig.generated.json 2> /tmp/ssh-profile-warnings.txt

# 也可以只收集实际使用的文件，支持 /proc/<pid>/exe。
sh collector/security_audit/scripts/collect_ssh_profile_info.sh \
  /bin/bash /bin/zsh /usr/sbin/sshd /usr/libexec/openssh/sshd-session \
  > /tmp/ebpfConfig.generated.json 2> /tmp/ssh-profile-warnings.txt

# 需要完整的符号表、反汇编和调试资料时，使用详细模式。
sh collector/security_audit/scripts/collect_ssh_profile_info.sh --verbose \
  /bin/bash /bin/zsh /usr/sbin/sshd \
  > /tmp/ssh-profile-info.txt 2>&1
```

默认不传路径时采集 Bash、Zsh、sshd 及常见 sshd-session 路径；传入路径时仅采集指定目标。
相同程序类型、架构和 Build ID 的条目自动去重。脚本提取实际符号及匹配的本地调试符号，
并在调用者中找到唯一直接解析调用时自动填写 Bash 的 `readerLoopReturn` 或 Zsh 的 `loopReturn`。
调用位置缺失或存在多个候选时保留 `UNRESOLVED`。Zsh 的 `interactiveOption` 需要结合当前
构建的 `INTERACTIVE` 下标人工核实，草稿中也会标记为 `UNRESOLVED`。

JSON 中存在 `UNRESOLVED` 时为待补全模板，运行时配置校验会拒绝这些占位值。脚本此时退出码为
`2`；正常提取完成为 `0`，参数、必要工具错误或无可采集程序时为 `1`。核对 `parserAbi` 与实际布局、补齐所需字段后，
再将完整条目放入正式配置。缺失的默认程序路径会在 stderr 提示并跳过。必要时检查详细报告或执行：

```bash
readelf -n /bin/bash
readelf -Ws /bin/bash
objdump -d --disassemble=reader_loop /bin/bash

# 符号在独立调试文件中时，从其符号表取得函数起止地址，替换下面的占位值。
objdump -d --start-address=0xSTART --stop-address=0xEND /bin/bash
```

剥离符号且没有匹配调试文件时，填写缺失地址需要匹配的调试包或经过核实的反汇编结果。
在目标构建验证多行命令、管道、内建命令、语法错误及非交互 SSH 命令后，再用于该环境。

### 通过 config.json 启动

程序固定读取**当前工作目录**下的 `config.json`，不是按二进制文件所在目录查找。标准部署时
应先进入同时包含 `node_exporter` 和 `config.json` 的目录，并确认其中的 `ebpf.enable` 已设置为
`true`：

```bash
cd /path/to/nodeExporter
grep -A 9 '"ebpf"' config.json
```

直接启动标准 `node_exporter` 二进制时，不需要再传 `--collector.ebpf` 或其他 eBPF 辅助参数：

```bash
cd /path/to/nodeExporter
sudo ./node_exporter \
  --web.listen-address=127.0.0.1:19100
```

使用本项目按架构构建的测试产物时，可使用以下命令：

```bash
# Linux amd64
sudo ./dist/node_exporter-ebpf-linux-amd64 \
  --web.listen-address=127.0.0.1:19100

# Linux arm64
sudo ./dist/node_exporter-ebpf-linux-arm64 \
  --web.listen-address=127.0.0.1:19100
```

独立验证 eBPF、暂时不启动其他默认 collector 时，可以继续使用：

```bash
sudo ./dist/node_exporter-ebpf-linux-amd64 \
  --web.listen-address=127.0.0.1:19100 \
  --collector.disable-defaults
```

`config.json` 会在 `--collector.disable-defaults` 处理后重新启用 eBPF collector。线上运行不要添加
该参数，以免关闭原有节点指标。通过 OneAgent 启动时同样不需要传 eBPF 参数，但必须确保
OneAgent 进程的工作目录中存在这份 `config.json`：

```bash
cd /path/to/oneagent
sudo ./OneAgent
```

`config.json` 根级的 `module` 数组用于其他独立 exporter，不需要添加 `ebpf_exporter`；eBPF
只由 `ebpf.enable` 控制。启动后可检查 collector 健康状态和默认日志文件：

```bash
curl -s http://127.0.0.1:19100/OneAgentMetrics \
  | grep 'node_scrape_collector_success{collector="ebpf"}'

ls -l ./ebpf-collector-*.log
```

健康指标为 `1` 表示 eBPF collector 正常运行。若配置了非空 `output`，应检查对应目录中的分片；
若配置为 `-`，事件写入 stdout，不会生成上述默认日志文件。

关闭 `proc` 但配置 PID 白名单时，内部仍会挂载 fork/exit 跟踪，用于传播后代范围并清理退出
PID，但不会输出 `process_*` 事件。启动日志会分别显示对外启用的模块和内部 hook。未配置 PID
白名单时会记录全量采集警告。

## 重新编译 C/BPF 对象

仓库已经包含 amd64 和 arm64 的嵌入对象，干净检出后构建 Go 二进制不需要安装 clang。只有
修改 `audit.c`、私有头文件或 BPF 数据结构后，才需要重新运行 C/BPF 生成流程。

生成环境需要 Go 1.24+、支持 BPF target 的 clang 和 llvm-strip：

```bash
clang --version
llvm-strip --version
```

以下命令均从 `collector/security_audit` 目录执行。

### 一次生成 amd64 和 arm64（推荐）

```bash
cd collector/security_audit
BPF2GO_CC=clang \
BPF2GO_STRIP=llvm-strip \
go generate
```

macOS 使用 Homebrew LLVM 时可以指定完整路径：

```bash
BPF2GO_CC=/opt/homebrew/opt/llvm/bin/clang \
BPF2GO_STRIP=/opt/homebrew/opt/llvm/bin/llvm-strip \
go generate
```

### 仅生成 amd64 对象

```bash
cd collector/security_audit
GOPACKAGE=securityaudit \
BPF2GO_CC=clang \
BPF2GO_STRIP=llvm-strip \
go run github.com/cilium/ebpf/cmd/bpf2go \
  -target amd64 \
  -tags linux \
  -type process_event \
  -type exec_event \
  -type network_event \
  -type file_event \
  -type signal_event \
  -type ssh_control_event \
  -type ssh_command_event \
  -type ssh_binary_key \
  -type ssh_session \
  -type process_context \
  -type runtime_config \
  bpf audit.c -- -I./include
```

生成文件：

```text
bpf_x86_bpfel.go
bpf_x86_bpfel.o
```

### 仅生成 arm64 对象

```bash
cd collector/security_audit
GOPACKAGE=securityaudit \
BPF2GO_CC=clang \
BPF2GO_STRIP=llvm-strip \
go run github.com/cilium/ebpf/cmd/bpf2go \
  -target arm64 \
  -tags linux \
  -type process_event \
  -type exec_event \
  -type network_event \
  -type file_event \
  -type signal_event \
  -type ssh_control_event \
  -type ssh_command_event \
  -type ssh_binary_key \
  -type ssh_session \
  -type process_context \
  -type runtime_config \
  bpf audit.c -- -I./include
```

生成文件：

```text
bpf_arm64_bpfel.go
bpf_arm64_bpfel.o
```

kprobe 的 PT_REGS 参数布局与架构相关，不能混用两个架构的对象。以上文件由 bpf2go 管理，
不要手工修改。

## 构建和打包独立二进制

以下命令从项目根目录执行。二进制通过 `cmd/node_exporter` 测试入口启动 node_exporter；BPF
对象已经嵌入二进制。

### Linux amd64

```bash
cd /nodeExporter
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
go build -trimpath -ldflags="-s -w" \
  -o dist/node_exporter-ebpf-linux-amd64 \
  ./cmd/node_exporter

# 使用 tar 包上传堡垒机进行测试
tar -czf node_exporter-ebpf-linux-amd64.tar.gz \
  -C dist node_exporter-ebpf-linux-amd64
sha256sum node_exporter-ebpf-linux-amd64.tar.gz
```

### Linux arm64

```bash
cd /nodeExporter
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
go build -trimpath -ldflags="-s -w" \
  -o dist/node_exporter-ebpf-linux-arm64 \
  ./cmd/node_exporter

# 使用 tar 包上传堡垒机进行测试
tar -czf node_exporter-ebpf-linux-arm64.tar.gz \
  -C dist node_exporter-ebpf-linux-arm64
sha256sum node_exporter-ebpf-linux-arm64.tar.gz
```

## 独立服务测试

首次验证建议使用 root。先创建输出目录：

```bash
sudo install -d -m 0700 /var/log/oneagent
```

### Linux amd64 启动命令

```bash
sudo ./dist/node_exporter-ebpf-linux-amd64 \
  --web.listen-address=127.0.0.1:19100 \
  --collector.disable-defaults \
  --collector.ebpf \
  --collector.ebpf.modules=proc,file,network,ops \
  --collector.ebpf.output=/var/log/oneagent/security-audit.jsonl \
  --collector.ebpf.output-max-size=1GB \
  --collector.ebpf.stats-interval=10s \
  --collector.ebpf.file-rw-mode=raw \
  --collector.ebpf.file-rw-aggregate-interval=1s
```
[Dockerfile](..%2F..%2FDockerfile)
### Linux arm64 启动命令

```bash
sudo ./dist/node_exporter-ebpf-linux-arm64 \
  --web.listen-address=127.0.0.1:19100 \
  --collector.disable-defaults \
  --collector.ebpf \
  --collector.ebpf.modules=proc,file,network,ops,ssh \
  --collector.ebpf.output=/var/log/oneagent/security-audit.jsonl \
  --collector.ebpf.output-max-size=1GB \
  --collector.ebpf.stats-interval=10s \
  --collector.ebpf.file-rw-mode=raw \
  --collector.ebpf.file-rw-aggregate-interval=5s
```

`--collector.disable-defaults` 只用于独立测试时关闭其他默认 collector。产生测试事件并检查
JSONL：

```bash
sh -c 'echo ebpf-test > /tmp/ebpf-test.txt'
cat /tmp/ebpf-test.txt
sudo tail -n 20 /var/log/oneagent/security-audit.jsonl
```

检查 eBPF collector 健康状态：

```bash
curl -s http://127.0.0.1:19100/OneAgentMetrics \
  | grep 'node_scrape_collector_success{collector="ebpf"}'
```

正常运行时应返回：

```text
node_scrape_collector_success{collector="ebpf"} 1
```

只采集指定根进程及其后代：

```bash
--collector.ebpf.pids=1200,1300
```

只启用进程和入站网络事件：

```bash
--collector.ebpf.modules=proc,network
```

在保留默认模块的同时显式启用 SSH 命令采集：

```bash
--collector.ebpf.modules=proc,file,network,ops,ssh
```

只验证 SSH 模块时可使用 `--collector.ebpf.modules=ssh`；如果 SSH 预检或挂载失败，eBPF
collector 会标记启动失败，node_exporter 仍继续提供其他 collector。

使用 5 秒文件读写聚合窗口：

```bash
--collector.ebpf.file-rw-mode=aggregate \
--collector.ebpf.file-rw-aggregate-interval=5s
```

aggregate 模式在内核按“UTC 窗口 + PID + device + inode + 读写方向”合并成功的正字节 I/O，
只把窗口汇总送入共享 RingBuffer，同时减少传输量和 JSONL 行数。原有 JSON 字段及窗口配置
保持一致；`raw` 仍逐次传输。open/close 等其他事件继续按原逻辑输出，本次没有添加自身进程过滤。

用户态按窗口定时调度内核导出器，因此文件在窗口内最后一次 I/O 后不再活跃，也能输出尾部
汇总。窗口封口会等待已登记的内核写者完成；迟到写者转入新窗口。导出遇到 RingBuffer 满时
保留 map 中的计数并重试；请求序号防止重试造成重复输出。正常停止时先卸载生产探针，再
导出未完成窗口，避免停止过程中的日志写入继续产生新的聚合项。

聚合 map 是有界 HASH，最多 16384 个窗口/文件/进程/方向组合，不使用 LRU 静默淘汰。
它只在 aggregate 文件模式分配完整容量，raw 或未启用 file 时缩至一个元素。
新增健康计数：

- `file_io_aggregated`：已在内核合并的原始读写操作数。
- `file_aggregate_dropped`：map 满或重试窗口切换失败，未能接受的操作数，应持续监控。
- `file_aggregate_deferred`：导出因 RingBuffer 暂满而推迟的次数，数据仍保留，不等同于丢失。

`file_read_emitted`、`file_write_emitted` 在 aggregate 模式统计实际进入 RingBuffer 的汇总条数。
大量不同文件或 open/close 仍可能形成压力；聚合不保证任意负载下都不会丢弃事件。

## OneAgent 线上启动

OneAgent 必须先升级到包含该模块的 node_exporter 依赖并重新编译。正式启动时可以使用上述
`config.json` 配置，也可以继续直接向 OneAgent 进程传递 eBPF 参数：

```bash
sudo ./OneAgent \
  --collector.ebpf \
  --collector.ebpf.modules=proc,file,network,ops \
  --collector.ebpf.output=/var/log/oneagent/security-audit.jsonl \
  --collector.ebpf.output-max-size=1GB \
  --collector.ebpf.stats-interval=10s \
  --collector.ebpf.file-rw-mode=raw \
  --collector.ebpf.file-rw-aggregate-interval=1s
```

线上不要添加 `--collector.disable-defaults`，否则会关闭原有默认节点指标。默认
`--collector.ebpf.output=-` 会把 JSONL 写到 stdout，不执行文件切分。指定文件路径后，模块按
服务器本地日期和容量自动切分；进程重启时会续写当天未满的最大分片。OneAgent 在审计
启动成功后及每小时调用内置脚本清理当前输出模板的过期分片。清理失败会记录到运行日志，
审计继续采集并在下一个周期重试。每个输出模板应由单个 OneAgent 实例使用。

如果 OneAgent 运行在容器中，需要确保容器能够访问主机 `/sys/kernel/btf` 和目标进程 PID
视图，并具备足够的 BPF 权限；具体能力配置需要结合目标发行版、内核和容器运行时验证。

## JSONL 示例

以下示例使用 UTC+8。

入站 IPv4：

```json
{"receivetime":"2026-08-27T10:30:00.423456789+08:00","event_type":"inet_csk_accept","pid":4210,"tid":4213,"uid":1000,"gid":1000,"comm":"server","direction":"inbound","protocol":"tcp","family":"ipv4","local_ip":"10.0.0.10","local_port":8443,"remote_ip":"10.0.0.20","remote_port":51342}
```

命令执行和文件读取：

```json
{"receivetime":"2026-08-27T16:00:00.123456789+08:00","event_type":"process_exec","pid":4210,"tid":4210,"ppid":1200,"uid":1000,"gid":1000,"comm":"less","executable":"/usr/bin/less","argv":["less","/var/log/messages"],"argv_truncated":false}
{"receivetime":"2026-08-27T16:00:00.125456789+08:00","event_type":"file_read","pid":4210,"tid":4210,"uid":1000,"gid":1000,"comm":"less","path":"/var/log/messages","path_resolved":true,"device":2049,"inode":123456,"requested_bytes":4096,"bytes":4096}
```

信号发送：

```json
{"receivetime":"2026-08-27T16:02:00.125456789+08:00","event_type":"signal_send","pid":4500,"tid":4500,"uid":1000,"gid":1000,"comm":"bash","syscall":"kill","signal":15,"target_kind":"process","target_pid":4210,"success":true,"errno":0}
```

SSH 命令输入：

```json
{"receivetime":"2026-11-03T10:03:04.600+08:00","event_time":"2026-11-03T10:03:04.590+08:00","event_type":"ssh_command","connection_key":"4026531840__51782","command_id":"4210_4210_99887766","pid":4210,"tid":4210,"uid":1000,"shell":"bash","username":"alice","sshd_pid":4200,"socket_fd":4,"remote_ip":"192.0.2.10","remote_port":52345,"command":"cat 1.txt","source":"bash_read_command","truncated":false,"incomplete":false,"invalid_utf8":false,"metadata_complete":true}
```

`source` 为 `bash_read_command`、`zsh_parse_event` 或 `ssh_exec`。其中 `ssh_exec` 表示
`ssh user@host 'command'` 的非交互远程命令来源，不代表通用 execve 或脚本内部语句追踪。
`connection_key` 格式为 `<netns>__<socket_inode>`（十进制）。同一 TCP 连接上复用的 SSH 会话
共享该键，各条命令仍独立输出。无法确认 socket 时保留命令，连接键为 null，
`metadata_complete=false`；这不表示命令文本不完整。该键不用于跨主机或长期全局去重。
`command_id` 格式为 `<pid>_<tid>_<boot_ns>`，其中 `boot_ns` 是开始采集命令时相对于系统
启动的纳秒数。同一条命令的分块共享 ID；远程 shell 的执行确认不改变原始 ID。
`socket_fd` 仅在 `sshd_pid` 对应进程内有意义，是观察时的 SSH TCP socket 描述符，不能用作唯一标识。
`username` 是 SSH 登录账号，`uid` 是采集时的执行身份；sudo/嵌套 shell 不覆盖登录账号。
`remote_ip` 是服务端看到的 TCP 对端，代理或跳板后的原始客户端地址不由本模块推断。
`event_time` 从探针的 CLOCK_BOOTTIME 时间戳换算为本地时间，`receivetime` 保留用户态接收时间。
缺失连接键、用户名、来源地址或描述符时对应字段为 null，`metadata_complete=false`。
已有会话的登录账号仅从内核 audit loginuid 与目标文件系统的账号表恢复；未设置 loginuid、
仅存在于远端 NSS 的账号或无法唯一解析的 UID 保留未知，避免将 sudo 后的用户误认为 SSH 登录用户。

## 限制和运维注意事项

- eBPF 事件只写入 JSONL，不生成自定义 Prometheus 事件指标；Prometheus 只暴露 collector 的
  通用成功状态和采集耗时。
- 不支持运行时热切换。config 和命令行辅助参数仅在进程启动且 eBPF 开启时解析。
- SSH 命令日志默认关闭。启用后，命令参数可能包含敏感内容，有权进入日志所在目录的本机用户可以读取日志。
- 每个成功解析的顶层语法单元输出一条事件。多行复合命令、管道、列表和函数定义不会按行拆分。
  文本由 Bash 解析树或 Zsh wordcode 重建，空白和注释不保证与输入一致；空行、语法错误、
  未完成输入、`read` / `vared` 数据及嵌套解析不输出。事件不代表执行成功。
- 交互探针按 `ebpfConfig.json` 中的程序类型、架构、ELF Build ID 匹配已验证的构建；
  Bash 优先使用 `bpf_loop`（上游 Linux 5.17 起支持），缺少该 helper 时使用有界循环（例如 Linux 5.10）。
  两种循环使用相同的快照上限。未知构建会报告对应 shell 不可采集。解析快照缺块、超限或无法重建时丢弃整条并计数。
- 单条命令或解析快照最多 64 KiB。对于非交互 OpenSSH 命令，`truncated` 表示超过采集上限，
  `incomplete` 表示缺块、读取失败或等待超时，`invalid_utf8` 表示字符替换。缺失最终块时
  在 5 秒后或正常退出时输出已捕获前缀并标记 incomplete；未获成功 exec 确认的远程请求不输出，
  计入 `unconfirmed_remote_discarded`。最多保留 1024 条待组装输入。
- 自动发现标准安装位置与 /proc 中运行的 shell；5 秒校准并根据进程变化刷新。
  新的非标准路径首次发现和挂载前可能存在采集窗口，已有连接只恢复当前元数据，无法补采历史命令。
- uprobe 优先使用匹配配置中的 ELF 地址，未配置的 OpenSSH 函数从真实二进制或 Build ID 一致的本地
  调试符号（`.build-id` 或 `.gnu_debuglink`）定位。配置函数地址需要核实其 ABI。
  `security_audit SSH probe` 日志明确列出已挂载和缺失符号的目标；缺失符号的目标不具备完整覆盖。
  OpenSSH 的 `sshd_command`（`do_child`）和 `sshd_metadata` 分开挂载并分别报告状态。
  元数据组失败时仍尝试采集命令；连接信息由 `/proc` 尽力补齐，无法确认时连接键为 null。
  根权限/BPF 基础设施加载失败时保留原有 SSH 模块隔离回退；目标符号缺失时每轮发现会重试并仅在状态变化时报告。
- 初始化或运行失败后不会自动重试；修复环境或权限问题后需要重启进程。
- RingBuffer 满时不会阻塞业务进程，但可能丢失审计事件，应关注周期统计中的
  `ringbuf_dropped`。
- 首版不覆盖 mmap、splice/sendfile、io_uring、close_range、rename、truncate、chmod、link
  和 symlink 创建。
- 文件输出按本地日期和大小轮转。每次打开分片追加时设置为 `0644`，包括重启时重新打开的分片。

## 总结

该模块以 Linux 5.10+BTF 为基础，通过能力探测在 tracing 和 kprobe 后端之间选择，将成功
命令执行、实际文件字节传输、删除、信号发送和本机入站 TCP 连接统一输出为私有权限 JSONL，
并支持 PID 根白名单及后代继承。作为 node_exporter 的默认关闭 collector，它在异常时只降级
eBPF 能力，不中断 OneAgent 和其他采集器。


## 输出结果分析语句
```bash
file=logs/security-audit-nodeExporter.jsonl
counts=$(grep -o '"event_type":"[^"]*"' "$file" | cut -d '"' -f4 | sort | uniq -c | sort -nr)
total=$(printf '%s\n' "$counts" | awk '{sum += $1} END {print sum}')
printf '%s\n' "$counts" | awk -v total="$total" '{printf "%-24s %12d  %6.2f%%\n", $2, $1, $1 * 100 / total}'
```


全量日志查询
