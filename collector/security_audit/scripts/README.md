# Script Introduce

## View Dwarf & BTF of bash in Server

### 1.check bash BTF (Probably not)

```shell
# 查看 bash 二进制是否有 .BTF 段
readelf -S $(which bash) | grep -i btf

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