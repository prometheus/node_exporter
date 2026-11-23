# Script Introduce

## View Dwarf & BTF of bash in Server

### 1.check bash BTF (Probably not)

```shell
# 查看 bash 二进制是否有 .BTF 段
readelf -S $(which bash) | grep -i btf

# 查看 bash 对应 debug 文件名称，可去 /use/lib/debug/ 下寻找同名文件
readelf --string-dump=.gnu_debuglink $(which bash)

# 当前 shell 的 Build ID
readelf -n "/proc/$$/exe" | grep 'Build ID'

# bash 的 Build ID
readelf -n $(which bash) | grep -i "build id"

# 或用 bpftool 尝试 dump（如果文件没有 BTF 会报错）
bpftool btf dump file $(which bash)
```

### 2.bash DWARF
你需要安装对应发行版的 bash-debuginfo 包。例如在 RHEL/CentOS/Rocky 系上，debuginfo 包通常以 bash-debuginfo-*.rpm 形式存在于 debug 仓库中。安装后，调试信息可能位于 /usr/lib/debug/ 下对应路径，或直接嵌在带调试符号的 bash 二进制中。

### 3.generate BTF from DAWRF by pahole
```shell
# 从带 DWARF 的 bash 二进制生成独立的 BTF 文件
pahole --btf_encode_detached=bash.btf /path/to/bash-with-dwarf
```

## View log statistics

### 1. stat event type ratio
```shell
# 统计日志
./event_ratio.sh "ebpf-collector-2026-11-20-01.log"
```

## File Device and Inode

以下命令在目标 Linux 服务器上执行；示例文件为 `/tmp/tmp.txt`，Device 为 `253,3`，Inode 为 `135`。

### 1. 查看文件 Device、Inode

```shell
stat -- /tmp/tmp.txt
```

示例输出：

```text
Device: 253,3   Inode: 135   Links: 1
```

`253` 是主设备号，`3` 是次设备号，`135` 是 inode。

### 2. 根据 Device、Inode 找到文件

先根据主、次设备号查找挂载目录（命令中使用冒号分隔）：

```shell
findmnt -rn -S 253:3 -o TARGET
```

假设输出为 `/`，在该文件系统内查找 inode：

```shell
sudo find / -xdev -inum 135 -print
```

如果挂载目录为 `/data`，将命令中的 `/` 替换为 `/data`；存在多个挂载目录时，分别查找。
`-xdev` 避免跨文件系统搜索，因为不同设备可能具有相同的 inode。
硬链接可能返回多个路径；已删除的文件无法通过目录遍历找到。

### 3. 根据 Device 计算内核 device

审计日志的 `device` 取自内核 `s_dev`，计算公式为 `(主设备号 << 20) | 次设备号`。
inode 用于定位文件，不参与设备号计算。以下命令需要 Python 3：

```shell
# 将最后两个参数替换为主设备号、次设备号。
python3 -c 'import sys; print((int(sys.argv[1]) << 20) | int(sys.argv[2]))' 253 3
```

输出为 `265289731`，对应日志中的 `"device":265289731`。

也可以直接根据文件路径计算：

```shell
python3 -c 'import os,sys; d=os.stat(sys.argv[1]).st_dev; print((os.major(d)<<20)|os.minor(d))' /tmp/tmp.txt
```

## SSH 偏移量计算

适用于 Linux amd64、arm64 上的 Bash 和 Zsh。生成结果是可合入 OneAgent `ebpfConfig.json` 的单条偏移量配置。工具按程序类型、ELF 架构和完整 GNU Build ID 匹配构建。

### 包内文件

| 文件 | 用途 |
| --- | --- |
| `collect_ssh_profile_metadata.sh` | 从实际 SSH 会话采集当前 shell 和 `PATH` 中的 Bash/Zsh，输出架构、Build ID、版本、发行版和可取得的包版本。可同时导出 ELF。 |
| `generate_ssh_profile.py` | 日常生成入口。优先查已有配置和可选的 autocheck 结果，缺失时解析匹配的 ELF 和调试符号。 |
| `ssh-profile` | Linux 原生 Go 工具，负责静态解析 ELF/DWARF、检查偏移和 ABI，也可独立校验生成的 JSON。 |
| `update_ssh_profiles.py` | 提供下载、解包和 JSON 写入功能。也可单独运行，用于批量维护、官方包检查和审核后入库。 |
| `ebpfConfig.json` | 随包附带的离线库快照，供生成脚本查找可以复用的条目。 |
| `OneAgent SSH 偏移量工具包使用说明.md` | 本说明，包含现场步骤、故障处理和参数表。 |

### 使用步骤

#### 1. 选包并解压

在运行工具的 Linux 机器上执行 `uname -m`。结果为 `x86_64` 时选 amd64 包，结果为 `aarch64` 时选 arm64 包。脚本需要 Python 3.8+。解析 ELF 需要 `readelf` 或 `llvm-readelf`。下面以 arm64 为例。

```sh
tar -xzf oneagent-ssh-profile-linux-arm64.tar.gz
cd oneagent-ssh-profile-linux-arm64
```

#### 2. 在实际 SSH 会话中采集

在待适配的 SSH 会话里直接执行。采集脚本通过父进程确定会话实际运行的 ELF。

```sh
sh ./collect_ssh_profile_metadata.sh --output ssh-profile-info.json
```

如需带到维护机，可在上面命令中追加 `--export-elf ./shell-elf`。采集 JSON 的 `executables` 用 `source=session` 标记当前会话，用 `source=path` 标记从 `PATH` 找到的程序。缺失字段的原因见 `warnings`。

#### 3. 按联网条件生成

**宿主机可以联网。** 从解压目录运行：

```sh
python3 ./generate_ssh_profile.py --mode host \
  --info ssh-profile-info.json --output sshProfiles.json
```

已有 OneAgent 自检报告时，可追加 `--autocheck /路径/ssh_profile_autocheck.txt`。

**CTyunOS 宿主机需要下载时。** 使用 RPM/DNF 的 CTyunOS 版本共用此步骤。用 `dnf repolist --all` 查现场配置的官方软件包和调试仓库 ID，将示例值替换成实际 ID。每个仓库传一次 `--repoid`。下载和解包需要可用的 `dnf download` 与 `bsdtar`。

```sh
dnf repolist --all
dnf download --help
python3 ./generate_ssh_profile.py --mode host \
  --info ssh-profile-info.json --output sshProfiles.json \
  --repoid OFFICIAL_BINARY_REPO --repoid OFFICIAL_DEBUG_REPO
```

**宿主机离线，维护机可以联网。** 把 `ssh-profile-info.json` 带到维护机。Linux 维护机解压与自身架构匹配的工具包，在工具包目录执行：

```sh
python3 ./generate_ssh_profile.py --mode local \
  --info ssh-profile-info.json --output sshProfiles.json
```

macOS 维护机可在仓库根目录执行 `go build -o ssh-profile ./cmd/ssh_profile`，再以 `python3 collector/security_audit/scripts/generate_ssh_profile.py --mode local ...` 运行，确保 `readelf` 或 `llvm-readelf` 在 `PATH`。

**维护机使用离线 RPM 或现场导出的 ELF。** CTyunOS 现场源无法从维护机访问时，带走对应构建的 RPM 和调试 RPM，再运行：

```sh
python3 ./generate_ssh_profile.py --mode local --no-network \
  --info ssh-profile-info.json --output sshProfiles.json \
  --binary-package /path/to/shell.rpm --debug-package /path/to/shell-debuginfo.rpm
```

已经导出 shell ELF 时可以将 `--binary-package` 换成 `--binary /path/to/shell.elf`。已取得匹配的 `.debug` 时可以将 `--debug-package` 换成 `--debug-file /path/to/shell.debug`。解包需要 `bsdtar`，DEB 类软件包还需要 `ar`。维护机仍无法生成时，将采集 JSON、诊断和可取得的文件发给 Codex，并注明 `ssh_profile_generate`。

生成退出码为 `0` 表示成功。退出码为 `2` 时查看诊断文件，默认是 `sshProfiles.json.diagnostics.json`。重复使用同一输出路径时，以当次退出码和诊断为准。

| CTyunOS 诊断 | 处理 |
| --- | --- |
| 缺少 `--repoid` 或找不到精确 RPM | 用 `dnf repolist --all` 核对官方仓库 ID 和所需包是否存在。 |
| 缺少或无法识别精确 RPM 信息 | 在目标机检查 `rpm -qf /实际/shell/路径`，然后重新采集。 |
| 缺少 `dnf download` 或 `bsdtar` | 在现场环境准备相应工具，或交给维护机使用解包后的 ELF 和调试文件。 |
| 找不到匹配的 Build ID 或 ABI 校验失败 | 核对采集信息和原文件。ABI 校验失败的具体原因见诊断中的 `attempts`。 |

#### 4. 合入 OneAgent 并验证

1. 把生成文件的单个对象加入 OneAgent 工作目录中 `ebpfConfig.json` 的 `sshProfiles` 数组。保留其他构建，同一 `programType + arch + buildId` 只保留一条。
2. 按现场方式重启。按 Build ID 查看 `ssh_profile_autocheck.txt`。报告位于 `ebpf.output` 的父目录。若输出为 `-`，报告位于 OneAgent 工作目录。验证离线回退时，在自动解析不可用的节点确认 `selectedSource=offline`。
3. 在启动日志确认 `enabled_modules` 包含 `ssh`，再核对同一 ELF 的 `SSH profile matched` 和 `SSH probe` 的 `attached` 状态。
4. 新开同一构建的 SSH 会话，输入带唯一标记的单行和续行命令。按 PID、时间和标记检查两条 `ssh_command` 事件。Bash 的 `source` 为 `bash_read_command`，Zsh 为 `zsh_parse_event`。续行应归入同一个顶层输入事件。

### 参数速查

#### `collect_ssh_profile_metadata.sh`

调用方式为 `sh ./collect_ssh_profile_metadata.sh`。

| 参数 | 说明 |
| --- | --- |
| `--output FILE` | 必填。写入采集 JSON，例如 `ssh-profile-info.json`。 |
| `--export-elf DIR` | 可选。导出识别到的 Bash/Zsh ELF，把采集到的文件复制到指定目录，文件名包含程序类型、架构和 Build ID。 |
| `-h`、`--help` | 查看命令帮助。 |

#### `generate_ssh_profile.py`

调用方式为 `python3 ./generate_ssh_profile.py`。

| 参数 | 说明 |
| --- | --- |
| `--mode host\|local` | 必填。`host` 在目标 Linux 检查实际 shell ELF。`local` 在维护机按采集信息查询官方构建或使用传入文件。 |
| `--info FILE` | 必填。采集脚本生成的 JSON。 |
| `--output FILE` | 必填。选择独立的输出路径，例如 `sshProfiles.json`。 |
| `--diagnostics FILE` | 指定诊断文件路径。默认是 `<输出文件名>.diagnostics.json`。 |
| `--program-type bash\|zsh` | 选择采集文件内的程序。默认用会话中的 Bash/Zsh，其他 shell 会话默认选采集到的 `PATH` 中的 Bash。 |
| `--library FILE` | 指定用于复用的离线配置。解压目录默认使用随包的 `ebpfConfig.json`。 |
| `--autocheck FILE` | 指定 OneAgent 自检报告，生成器按完整构建身份查找已选中条目。 |
| `--tool FILE` | 指定 `ssh-profile` 的路径。解压目录默认使用随包二进制。 |
| `--binary FILE` | 指定从现场导出的 shell ELF。与 `--binary-package` 二选一。 |
| `--binary-package FILE` | 指定包含目标 shell 的软件包，例如 `.deb` 或 `.rpm`。 |
| `--debug-file FILE` | 指定与目标 ELF 对应的独立调试 ELF。与 `--debug-package` 二选一。 |
| `--debug-package FILE` | 指定包含匹配调试 ELF 的软件包，例如 `.deb`、`.ddeb` 或 `.rpm`。 |
| `--no-network` | 禁用自动下载，使用已有配置或本地文件。适用于两种模式。 |
| `--repoid ID` | CTyunOS 宿主机模式中，按需下载所使用的官方 DNF 仓库 ID。可重复传入。 |
| `-h`、`--help` | 查看命令帮助。 |

#### `ssh-profile`

通常由生成脚本调用。也可在工具包目录手工校验一条输出配置：

```sh
./ssh-profile --validate-config < sshProfiles.json
```

| 参数 | 说明 |
| --- | --- |
| `--binary FILE` | 解析模式必填，指向目标 Bash/Zsh ELF。校验模式可选，额外核对 Build ID、架构及地址范围。 |
| `--program-type bash\|zsh` | 指定解析类型。默认取 ELF 文件名。使用导出的带 Build ID 文件名时应明确指定。 |
| `--debug-file FILE` | 指定匹配调试 ELF。省略时，解析器查找 ELF 内和本地常见位置的调试信息。 |
| `--source-dir DIR` | 指定官方源码目录，用于记录相关文件的 SHA-256 作为佐证。 |
| `--output FILE` | 写入带 `checks` 和 `sshProfiles` 的解析诊断 JSON。默认 `-`，即 stdout。日常可合入配置由生成脚本输出。 |
| `--validate-config` | 从 stdin 校验含一个条目的配置。该模式可额外传 `--binary`。 |
| `-h`、`--help` | 查看命令帮助。 |

#### `update_ssh_profiles.py`

维护场景使用。每次选择 `--fetch-matrix`、`--inspect-package`、`--import-profile` 中的一种。

| 参数 | 说明 |
| --- | --- |
| `--fetch-matrix` | 批量下载预定义发行版矩阵的官方文件，生成候选并更新来源清单。 |
| `--only DISTRO:VERSION:ARCH` | 限制矩阵范围，例如 `Debian:12:arm64`。可重复传入。 |
| `--inspect-package FILE` | 离线检查已有的官方 `.deb` 或 `.rpm`。同时传 `--origin-json`。 |
| `--origin-json FILE` | 官方包的来源和 SHA-256 说明，用于核对待检查的包。 |
| `--debug-file FILE` | 为 `--inspect-package` 提供匹配的调试 ELF。 |
| `--source-dir DIR` | 为 `--inspect-package` 提供可选的官方源码佐证。 |
| `--import-profile FILE` | 把有功能验收证据的候选条目导入指定离线库。同时传 `--verification-report`。 |
| `--verification-report FILE` | 实际探针与采集功能验证报告，必须与候选配置匹配。 |
| `--cache-dir DIR` | 下载和候选结果目录。默认 `/tmp/ssh-profile-official`。 |
| `--tool FILE` | 解析工具路径。默认 `./ssh-profile`。 |
| `--manifest FILE` | 来源清单路径。默认 `collector/security_audit/ssh_profile_sources.json`，相对于当前工作目录。 |
| `--library FILE` | 待维护的离线库路径。默认 `ebpfConfig.json`，相对于当前工作目录。 |
| `-h`、`--help` | 查看命令帮助。 |
