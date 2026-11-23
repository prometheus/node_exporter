#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
    printf 'Usage: %s LOG_FILE\n' "${0##*/}" >&2
    exit 2
fi

if [[ ! -f "$1" || ! -r "$1" ]]; then
    printf 'Cannot read log file: %s\n' "$1" >&2
    exit 1
fi

export LC_ALL=C

# The collector writes receivetime first, then an optional SSH event_time, then event_type.
awk '
    /}[[:space:]]*$/ && /^[[:space:]]*\{[[:space:]]*"receivetime"[[:space:]]*:[[:space:]]*"[^"]+"[[:space:]]*,/ {
        sub(/^[^,]*,[[:space:]]*/, "")
        sub(/^"event_time"[[:space:]]*:[[:space:]]*"[^"]+"[[:space:]]*,[[:space:]]*/, "")
        if (sub(/^"event_type"[[:space:]]*:[[:space:]]*"/, "") &&
            match($0, /^[a-z0-9_]+"[[:space:]]*[,}]/)) {
            event = substr($0, 1, index($0, "\"") - 1)
            count[event]++
        }
    }
    END {
        for (event in count)
            printf "%d %s\n", count[event], event
    }
' < "$1" |
    sort -k1,1nr -k2,2 |
    awk '
        BEGIN { printf "%-32s %12s %10s\n", "EVENT_TYPE", "COUNT", "PERCENT" }
        { count[NR] = $1; event[NR] = $2; total += $1 }
        END {
            for (i = 1; i <= NR; i++)
                printf "%-32s %12d %9.2f%%\n", event[i], count[i], 100 * count[i] / total
        }
    '
