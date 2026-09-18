# node_exporter eBPF 安全审计采集器

`security_audit` 是集成在 `node_exporter` 中的可选只读 eBPF 安全审计模块。它采集进程
生命周期、成功执行命令的有界参数、文件活动、信号操作，以及本机应用接受的入站
IPv4/IPv6 TCP 连接，并将每个事件输出为一行 JSON。它不阻断、修改或转发进程、文件与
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

四个逻辑模块共享同一套 CO-RE 对象、RingBuffer 和 PID 范围，不会重复加载基础设施：

| 模块 | 事件 | 说明 |
| --- | --- | --- |
| `proc` | `process_fork`、`process_exec`、`process_exit` | 采集进程组首领的创建、成功 exec 和退出；普通线程 clone 不输出 fork 事件。exec 的 argv 最多 20 项、单项 256 字节、总计 4096 字节。 |
| `file` | `file_open`、`file_read`、`file_write`、`file_close`、`file_unlink`、`directory_remove` | 采集文件打开、实际成功读写、关闭、删除和目录删除结果，不读取文件内容或用户缓冲区。 |
| `network` | `inet_csk_accept` | 采集本机 TCP 服务接受的入站 IPv4/IPv6 连接；首版不采集主动出站连接。 |
| `ops` | `signal_send` | 采集 `kill`、`tkill`、`tgkill` 和 `pidfd_send_signal` 的实际调用结果。 |

`receivetime` 是 Go 用户态从 RingBuffer 收到事件时记录的 UTC 时间。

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
  -> raw 输出或用户态窗口聚合
```

## 运行环境和内核兼容

运行时要求：

- Linux 5.10 或更高版本。
- amd64 或 arm64 架构。
- 内核提供可读取的 BTF，通常位于 `/sys/kernel/btf/vmlinux`，或执行 `uname -r` 命令查看系统内核版本。
- 使用 root 或具备等价 BPF 加载、程序挂载、memlock 调整及目标进程访问权限的账号。

上线前可执行以下检查：

```bash
uname -r
uname -m
test -r /sys/kernel/btf/vmlinux && echo "BTF OK" || echo "BTF MISSING"
```

模块启动时依次校验参数、版本和架构、内核 BTF、fentry 实际加载/挂载能力、后端选择，最后
加载和挂载正式对象。不能只根据 `uname` 判断 trampoline 能力，因为发行版可能回移内核能力
或修改内核配置。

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

只加载已启用模块最终选中的 BPF 程序。必要程序加载或挂载失败时会回滚本次 eBPF 资源，
记录明确错误并停止 eBPF 后台任务，但不会退出 node_exporter 或 OneAgent，也不会影响其他
collector。后续抓取会返回以下健康状态，当前版本不会自动重试：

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
| `--collector.ebpf.modules` | `proc,file,network,ops` | 启用的模块；未知模块或空列表会在启用 eBPF 后校验失败。 |
| `--collector.ebpf.output` | `-` | JSONL 输出路径模板；`-` 表示 stdout。文件输出会增加本地日期和数字分片，例如 `security-audit-2026-09-17-01.jsonl`，并强制设置为 `0600`。 |
| `--collector.ebpf.output-max-size` | `1GB` | 单个 JSONL 分片的最大容量，使用二进制换算；支持 `512MB`、`2GB`、`1GiB` 等格式。达到阈值或跨日时切换分片。 |
| `--collector.ebpf.stats-interval` | `10s` | 内核统计输出周期；`0` 关闭周期统计，负数无效。 |
| `--collector.ebpf.file-rw-mode` | `raw` | `raw` 逐次输出成功读写；`aggregate` 在用户态聚合。 |
| `--collector.ebpf.file-rw-aggregate-interval` | `1s` | 聚合窗口，只接受 `1s`、`5s`、`10s`、`30s`、`60s`；raw 模式下不生效。 |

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
  --collector.ebpf.modules=proc,file,network,ops \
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

使用 5 秒文件读写聚合窗口：

```bash
--collector.ebpf.file-rw-mode=aggregate \
--collector.ebpf.file-rw-aggregate-interval=5s
```

aggregate 模式减少 JSONL 行数，但不减少内核 RingBuffer 流量。

## OneAgent 线上启动

OneAgent 必须先升级到包含该模块的 node_exporter 依赖并重新编译。正式启动时直接向 OneAgent
进程传递 eBPF 参数；node_exporter 会从同一进程的启动参数中读取这些配置：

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
服务器本地日期和容量自动切分；进程重启时会续写当天未满的最大分片。历史分片不会自动删除
或压缩，部署环境需根据磁盘容量配置独立清理策略。

如果 OneAgent 运行在容器中，需要确保容器能够访问主机 `/sys/kernel/btf` 和目标进程 PID
视图，并具备足够的 BPF 权限；具体能力配置需要结合目标发行版、内核和容器运行时验证。

## JSONL 示例

入站 IPv4：

```json
{"receivetime":"2026-08-27T02:30:00.423456789Z","event_type":"inet_csk_accept","pid":4210,"tid":4213,"uid":1000,"gid":1000,"comm":"server","direction":"inbound","protocol":"tcp","family":"ipv4","local_ip":"10.0.0.10","local_port":8443,"remote_ip":"10.0.0.20","remote_port":51342}
```

命令执行和文件读取：

```json
{"receivetime":"2026-08-27T08:00:00.123456789Z","event_type":"process_exec","pid":4210,"tid":4210,"ppid":1200,"uid":1000,"gid":1000,"comm":"less","executable":"/usr/bin/less","argv":["less","/var/log/messages"],"argv_truncated":false}
{"receivetime":"2026-08-27T08:00:00.125456789Z","event_type":"file_read","pid":4210,"tid":4210,"uid":1000,"gid":1000,"comm":"less","path":"/var/log/messages","path_resolved":true,"device":2049,"inode":123456,"requested_bytes":4096,"bytes":4096}
```

信号发送：

```json
{"receivetime":"2026-08-27T08:02:00.125456789Z","event_type":"signal_send","pid":4500,"tid":4500,"uid":1000,"gid":1000,"comm":"bash","syscall":"kill","signal":15,"target_kind":"process","target_pid":4210,"success":true,"errno":0}
```

## 限制和运维注意事项

- eBPF 事件只写入 JSONL，不生成自定义 Prometheus 事件指标；Prometheus 只暴露 collector 的
  通用成功状态和采集耗时。
- 不支持运行时热切换。辅助参数仅在进程启动且 eBPF 开启时解析。
- 初始化或运行失败后不会自动重试；修复环境或权限问题后需要重启进程。
- RingBuffer 满时不会阻塞业务进程，但可能丢失审计事件，应关注周期统计中的
  `ringbuf_dropped`。
- 首版不覆盖 mmap、splice/sendfile、io_uring、close_range、rename、truncate、chmod、link
  和 symlink 创建。
- 文件输出采用追加模式并强制为 `0600`，但不提供文件轮转。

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
