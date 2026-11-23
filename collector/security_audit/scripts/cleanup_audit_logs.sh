#!/bin/sh

# Each argument is a shard already checked against the output template and cutoff.
# Recheck the file type and append eligible paths to the arguments for one rm call.
for shard do
    shift
    if [ -f "$shard" ] && [ ! -L "$shard" ]; then
        set -- "$@" "$shard"
    fi
done
if [ "$#" -gt 0 ]; then
    exec /bin/rm -f -- "$@"
fi
