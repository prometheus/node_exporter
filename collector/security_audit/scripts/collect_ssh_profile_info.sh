#!/bin/sh
# Emit an sshProfiles JSON draft; --verbose prints the full read-only diagnostic report.

LC_ALL=C
export LC_ALL

# read_build_id returns only a hexadecimal GNU Build ID, keeping metadata out of JSON values.
read_build_id() {
    readelf -n "$1" 2>/dev/null | awk '/Build ID:/ && $3 ~ /^[0-9a-fA-F]+$/ { print tolower($3); exit }'
}

# json_debug_symbols adds symbols only from local debug files matching the executable's Build ID.
json_debug_symbols() {
    if [ -f "$1" ] && [ -n "$json_build_id" ] && [ "$(read_build_id "$1")" = "$json_build_id" ]; then
        readelf -Ws "$1" 2>/dev/null
    fi
}

# json_all_symbols gathers executable symbols and matching local debug symbols for one profile.
json_all_symbols() {
    readelf -Ws "$json_binary" 2>/dev/null
    if [ -n "$json_build_id" ]; then
        json_prefix=$(printf '%s' "$json_build_id" | cut -c1-2)
        json_suffix=$(printf '%s' "$json_build_id" | cut -c3-)
        json_debug_symbols "/usr/lib/debug/.build-id/$json_prefix/$json_suffix.debug"
    fi
    json_debug_name=$(readelf --string-dump=.gnu_debuglink "$json_binary" 2>/dev/null | awk '/\]/ {print $NF; exit}')
    case "$json_debug_name" in
        ''|*/*) ;;
        *)
            json_directory=$(dirname "${json_resolved:-$json_binary}")
            json_debug_symbols "$json_directory/$json_debug_name"
            json_debug_symbols "$json_directory/.debug/$json_debug_name"
            case "$json_directory" in
                /*) json_debug_symbols "/usr/lib/debug$json_directory/$json_debug_name" ;;
            esac
            ;;
    esac
}

# json_symbol_info returns a unique symbol's ELF address and size; conflicting addresses stay unresolved.
json_symbol_info() {
    printf '%s\n' "$json_symbols" | awk -v wanted="$1" '
        $7 != "UND" && $2 ~ /^[0-9a-fA-F]+$/ {
            name = $8
            sub(/@.*/, "", name)
            if (name == wanted && $2 !~ /^0+$/) {
                address = tolower($2)
                sub(/^0+/, "", address)
                if (!(address in sizes)) count++
                if (!(address in sizes) || $3 + 0 > sizes[address] + 0) sizes[address] = $3
            }
        }
        END {
            if (count == 1) for (address in sizes) print "0x" address, sizes[address]
        }'
}

# json_symbol_address extracts the address from the unique symbol result.
json_symbol_address() {
    json_symbol_info "$1" | awk '{ print $1 }'
}

# json_caller_return finds the next instruction after a unique direct call to the parser.
json_caller_return() {
    json_caller_info=$(json_symbol_info "$1")
    json_parser_address=$(json_symbol_address "$2")
    if [ -z "$json_caller_info" ] || [ -z "$json_parser_address" ] || ! command -v objdump >/dev/null 2>&1; then
        return
    fi
    json_caller_address=${json_caller_info% *}
    json_caller_size=${json_caller_info#* }
    # readelf reports a numeric size. Restrict it before evaluating the address range.
    case "$json_caller_size" in
        ''|*[!0-9a-fA-Fx]*) return ;;
    esac
    if [ "$((json_caller_size))" -le 0 ]; then
        return
    fi
    json_caller_end=$(printf '0x%x' "$((json_caller_address + json_caller_size))")
    objdump -d "--start-address=$json_caller_address" "--stop-address=$json_caller_end" "$json_binary" 2>/dev/null |
        awk -v target="$json_parser_address" '
            function normalized(value) {
                value = tolower(value)
                sub(/^0x/, "", value)
                sub(/^0+/, "", value)
                return value
            }
            /^[[:space:]]*[0-9a-fA-F]+:/ {
                address = $1
                sub(/:$/, "", address)
                if (pending) {
                    returns[normalized(address)] = 1
                    pending = 0
                }
                for (i = 2; i < NF; i++) {
                    if ($i ~ /^(bl|call|callq)$/ && $(i + 1) ~ /^(0x)?[0-9a-fA-F]+$/ &&
                        normalized($(i + 1)) == normalized(target)) pending = 1
                }
            }
            END {
                for (address in returns) count++
                if (count == 1) for (address in returns) print "0x" address
            }'
}

# json_offset prints one known schema field and records unavailable values for stderr diagnostics.
json_offset() {
    if [ -n "$json_offset_separator" ]; then
        printf ',\n'
    fi
    json_offset_separator=,
    if [ -z "$2" ]; then
        json_unresolved="$json_unresolved $1"
        printf '        "%s": "UNRESOLVED"' "$1"
    else
        printf '        "%s": "%s"' "$1" "$2"
    fi
}

# collect_json_binary emits one profile draft with addresses obtained from the actual executable.
collect_json_binary() {
    json_binary=$1
    if [ ! -f "$json_binary" ]; then
        printf 'Skipped missing executable: %s\n' "$json_binary" >&2
        return
    fi
    json_resolved=$(readlink -f "$json_binary" 2>/dev/null)
    json_name=$(basename "${json_resolved:-$json_binary}" | sed 's/ (deleted)$//')
    case "$json_name" in
        bash) json_type=bash; json_abi=bash_lp64_v1 ;;
        zsh) json_type=zsh; json_abi=zsh_lp64_v1 ;;
        sshd|sshd-session) json_type=sshd; json_abi=openssh_lp64_v1 ;;
        *) printf 'Skipped unsupported executable name: %s\n' "$json_binary" >&2; return ;;
    esac
    json_arch=$(readelf -h "$json_binary" 2>/dev/null | awk '
        /Class:.*ELF64/ { wide = 1 }
        /Data:.*little endian/ { little = 1 }
        /Machine:.*AArch64/ { arch = "arm64" }
        /Machine:.*X86-64/ { arch = "amd64" }
        END { if (wide && little) print arch }')
    json_build_id=$(read_build_id "$json_binary")
    json_unresolved=
    if [ -z "$json_arch" ]; then
        json_arch=UNRESOLVED
        json_unresolved="$json_unresolved arch"
    fi
    json_identity="$json_type:$json_arch:$json_build_id"
    if [ -n "$json_build_id" ]; then
        case " $json_seen " in
            *" $json_identity "*) return ;;
        esac
        json_seen="$json_seen $json_identity"
    else
        json_unresolved="$json_unresolved buildId"
    fi
    json_symbols=$(json_all_symbols)
    if [ -n "$json_profile_separator" ]; then
        printf ',\n'
    fi
    json_profile_separator=,
    printf '    {\n      "programType": "%s",\n      "arch": "%s",\n' "$json_type" "$json_arch"
    printf '      "buildId": "%s",\n      "parserAbi": "%s",\n' "${json_build_id:-UNRESOLVED}" "$json_abi"
    printf '      "addressType": "elf_vaddr",\n      "offsets": {\n'
    json_offset_separator=
    case "$json_type" in
        bash)
            json_offset readCommand "$(json_symbol_address read_command)"
            json_offset readerLoopReturn "$(json_caller_return reader_loop read_command)"
            json_offset interactiveShell "$(json_symbol_address interactive_shell)"
            json_offset sourceLevel "$(json_symbol_address sourcelevel)"
            json_offset globalCommand "$(json_symbol_address global_command)"
            ;;
        zsh)
            json_offset parseEvent "$(json_symbol_address parse_event)"
            json_offset loopReturn "$(json_caller_return loop parse_event)"
            # INTERACTIVE is a build-dependent option index and requires ABI/source verification.
            json_offset interactiveOption ""
            json_offset sourceLevel "$(json_symbol_address sourcelevel)"
            json_offset errFlag "$(json_symbol_address errflag)"
            ;;
        sshd)
            json_offset doChild "$(json_symbol_address do_child)"
            json_offset sshPacketGetConnectionIn "$(json_symbol_address ssh_packet_get_connection_in)"
            json_offset sshRemoteIpaddr "$(json_symbol_address ssh_remote_ipaddr)"
            json_offset sshRemotePort "$(json_symbol_address ssh_remote_port)"
            json_offset doSetusercontext "$(json_symbol_address do_setusercontext)"
            ;;
    esac
    printf '\n      }\n    }'
    if [ -n "$json_unresolved" ]; then
        printf '%s: UNRESOLVED fields:%s\n' "$json_binary" "$json_unresolved" >&2
        json_status=2
    fi
}

# show_command keeps tool failures in the report and continues collecting other evidence.
show_command() {
    printf '\n$'
    for argument do
        printf ' %s' "$argument"
    done
    printf '\n'
    if command -v "$1" >/dev/null 2>&1; then
        "$@" 2>&1 || printf 'UNRESOLVED: command failed\n'
    else
        printf 'UNRESOLVED: required tool %s is unavailable\n' "$1"
    fi
}

# show_required_symbols marks each unavailable symbol explicitly for the operator preparing a profile.
show_required_symbols() {
    symbol_file=$1
    case "$binary_type" in
        bash) required_symbols='read_command reader_loop interactive_shell sourcelevel global_command' ;;
        zsh) required_symbols='parse_event loop opts sourcelevel errflag' ;;
        *) required_symbols='do_child ssh_packet_get_connection_in ssh_remote_ipaddr ssh_remote_port do_setusercontext' ;;
    esac
    if command -v readelf >/dev/null 2>&1; then
        readelf -Ws "$symbol_file" 2>/dev/null | awk -v required="$required_symbols" '
            BEGIN { count = split(required, names, " ") }
            $7 != "UND" {
                for (i = 1; i <= count; i++) {
                    if ($8 == names[i]) addresses[names[i]] = "0x" $2
                }
            }
            END {
                for (i = 1; i <= count; i++) {
                    value = addresses[names[i]]
                    if (value == "") value = "UNRESOLVED"
                    printf "%s=%s\n", names[i], value
                }
            }'
    else
        printf 'UNRESOLVED: readelf is required for symbol addresses\n'
    fi
}

# show_debug_file prints local symbols and layout information for a matching debug-file candidate.
show_debug_file() {
    debug_file=$1
    if [ -f "$debug_file" ]; then
        printf '\nLocal debug candidate: %s (compare its Build ID with the executable)\n' "$debug_file"
        show_command readelf -n "$debug_file"
        show_command readelf -Ws "$debug_file"
        show_required_symbols "$debug_file"
        # Keep the complete type declarations so member offsets can be checked before choosing an ABI.
        show_command readelf --debug-dump=info "$debug_file"
    fi
}

# collect_binary reports link-time virtual addresses; runtime ASLR addresses are unnecessary here.
collect_binary() {
    binary=$1
    printf '\n========== ELF %s ==========\n' "$binary"
    if [ ! -f "$binary" ]; then
        printf 'UNRESOLVED: executable does not exist\n'
        return
    fi
    resolved_binary=$(readlink -f "$binary" 2>/dev/null)
    binary_type=$(basename "${resolved_binary:-$binary}" | sed 's/ (deleted)$//')
    show_command readlink -f "$binary"
    show_command stat -L "$binary"
    show_command findmnt -T "$binary" -n -o FSTYPE
    if command -v rpm >/dev/null 2>&1; then
        show_command rpm -qf "$binary"
    elif command -v dpkg-query >/dev/null 2>&1; then
        show_command dpkg-query -S "$binary"
    fi
    show_command readelf -h "$binary"
    show_command readelf -n "$binary"
    show_command readelf -lW "$binary"
    show_command readelf -SW "$binary"
    show_command readelf -Ws "$binary"
    show_required_symbols "$binary"
    show_command readelf --string-dump=.gnu_debuglink "$binary"
    case "$binary_type" in
        bash)
            show_command "$binary" --version
            show_command objdump -d --disassemble=reader_loop "$binary"
            ;;
        zsh)
            show_command "$binary" --version
            show_command objdump -d --disassemble=loop "$binary"
            ;;
        *)
            for function in do_child ssh_packet_get_connection_in ssh_remote_ipaddr ssh_remote_port do_setusercontext; do
                show_command objdump -d "--disassemble=$function" "$binary"
            done
            ;;
    esac
    if ! command -v readelf >/dev/null 2>&1; then
        return
    fi
    build_id=$(readelf -n "$binary" 2>/dev/null | awk '/Build ID:/ {print $3; exit}')
    case "$build_id" in
        ''|*[!0-9a-fA-F]*) printf 'UNRESOLVED: no GNU Build ID found\n' ;;
        *)
            prefix=$(printf '%s' "$build_id" | cut -c1-2)
            suffix=$(printf '%s' "$build_id" | cut -c3-)
            show_debug_file "/usr/lib/debug/.build-id/$prefix/$suffix.debug"
            ;;
    esac
    debug_name=$(readelf --string-dump=.gnu_debuglink "$binary" 2>/dev/null | awk '/\]/ {print $NF; exit}')
    case "$debug_name" in
        ''|*/*) ;;
        *)
            binary_dir=$(dirname "$binary")
            show_debug_file "$binary_dir/$debug_name"
            show_debug_file "$binary_dir/.debug/$debug_name"
            case "$binary_dir" in
                /*) show_debug_file "/usr/lib/debug$binary_dir/$debug_name" ;;
            esac
            ;;
    esac
    printf '\nReview required: verify parser structure layouts, and identify the instruction immediately after the top-level parser call.\n'
    printf 'callerReturn=UNRESOLVED (verify the return instruction address in the caller disassembly)\n'
    printf 'Use matching debug symbols or verified disassembly to fill unresolved addresses.\n'
}

ssh_output_mode=json
while [ "$#" -gt 0 ]; do
    case "$1" in
        --verbose) ssh_output_mode=verbose; shift ;;
        --json) ssh_output_mode=json; shift ;;
        --help|-h)
            printf 'Usage: sh %s [--json|--verbose] [executable ...]\n' "$0"
            printf 'Default: JSON draft on stdout, diagnostics on stderr. Exit 2 means unresolved fields.\n'
            exit 0
            ;;
        --) shift; break ;;
        -*) printf 'Unknown option: %s\n' "$1" >&2; exit 1 ;;
        *) break ;;
    esac
done
if [ "$#" -eq 0 ]; then
    set -- /bin/bash /bin/zsh /usr/sbin/sshd /usr/lib/openssh/sshd-session /usr/libexec/sshd-session /usr/libexec/openssh/sshd-session
fi
if [ "$ssh_output_mode" = verbose ]; then
    show_command uname -srmo
    show_command cat /etc/os-release
    for binary_path do
        collect_binary "$binary_path"
    done
else
    for json_tool in readelf awk; do
        if ! command -v "$json_tool" >/dev/null 2>&1; then
            printf 'Required tool is unavailable: %s\n' "$json_tool" >&2
            exit 1
        fi
    done
    json_profile_separator=
    json_seen=
    json_status=0
    printf '{\n  "sshProfiles": [\n'
    for binary_path do
        collect_json_binary "$binary_path"
    done
    printf '\n  ]\n}\n'
    if [ -z "$json_profile_separator" ]; then
        printf 'No supported executable was collected.\n' >&2
        json_status=1
    fi
    exit "$json_status"
fi
