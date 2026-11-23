#!/bin/sh
# Pass the invoking session PID before replacing this helper process.
exec python3 "$(dirname "$0")/generate_ssh_profile.py" --collect-pid "$PPID" "$@"
