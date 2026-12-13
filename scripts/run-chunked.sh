#!/bin/bash
# Runs one command on the paths read from stdin, in groups that fit on one
# command line, where a hook or a gate would otherwise pipe them to xargs.
# The xargs of MSYS aborts when memory is tight (the assertion
# "bc_ctl.arg_max >= LINE_MAX" in its main), and a commit must not fail for
# that.
#
# Usage:
#   printf '%s\n' paths... | scripts/run-chunked.sh CMD [ARG...]
#
# A path's length counts with its separator, and a group is cut before the
# command line would pass 24,000 characters: CreateProcess accepts 32,767.
# Every path reaches the command once, in order. The command reads nothing:
# its stdin is /dev/null, because a child that inherited the list would
# take what is still in the pipe (MSYS relays a native child's stdin, and
# the relay drains it), and the paths after it would be lost. With no path
# the command does not run.
#
# The status is the one xargs reports: 123 when a run exits 1 to 125, and
# otherwise the failing run's own status, so a crash is still told apart.
# Rules: primitives/tools/gocognit/primitive.yml.

limit=24000

fixed=0
for arg in "$@"; do
  fixed=$((fixed + ${#arg} + 1))
done

batch=()
used=$fixed

# flush runs the command on the paths gathered so far and notes its status.
flush() {
  local status=0
  "$@" "${batch[@]}" </dev/null || status=$?
  batch=()
  used=$fixed
  if [ "$status" -ge 1 ] && [ "$status" -le 125 ]; then
    failed=1
  elif [ "$status" != 0 ]; then
    crashed=${crashed:-$status}
  fi
}

failed=0
crashed=
path=
while IFS= read -r path || [ -n "$path" ]; do
  size=$((used + ${#path} + 1))
  if [ ${#batch[@]} -gt 0 ] && [ "$size" -gt "$limit" ]; then
    flush "$@"
  fi
  batch+=("$path")
  used=$((used + ${#path} + 1))
done
[ ${#batch[@]} -eq 0 ] || flush "$@"

if [ -n "$crashed" ]; then
  exit "$crashed"
fi
[ "$failed" = 0 ] || exit 123
exit 0
