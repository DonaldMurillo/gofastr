#!/usr/bin/env bash
# session-links.sh message FILE | commits REVISION... | body | hook
#
# Refuses a link to a Claude Code session in what is about to be published:
# a commit message, the commits a git log range selects, or a pull request
# description on stdin. Exits 1 on a link and 2 when it cannot check.
#
# hook is Claude Code's PreToolUse hook. It reads the tool call on stdin and
# refuses, with exit 2, one that would publish a link: a git commit, a gh or
# curl write to GitHub, or a GitHub MCP tool, with the link in the call itself
# or in a file the command names. The MCP tools take text, not files.
set -uo pipefail

link='claude\.ai/code/(session_|cse_|cshk_)|^[[:space:]]*Claude-Session:'

# The same inside a command, where a line can start after a quote or a \n.
anywhere='claude\.ai/code/(session_|cse_|cshk_)[[:alnum:]]|Claude-Session:'
publishes='(^|[^[:alnum:]])(git[^|;&]*[[:space:]](commit|tag|notes|merge)|gh[^|;&]*[[:space:]](create|new|edit|comment|review|merge|close|reopen)|gh api.*[[:space:]](-[[:alpha:]]*[XfF][^[:space:]]*|--method|--field|--raw-field|--input)|curl.*api\.github\.com)([^[:alnum:]]|$)'

# The last commit of PR #1220, published with links before this check existed.
published=697188676c7ceb3a3bf6c5340cb7871b29958ded

refuse() {
  {
    echo "Claude session link in $1:"
    echo "$2"
    echo "This repository is public. Take out the claude.ai/code/session_ URL and the Claude-Session line."
    [ -z "${3:-}" ] || echo "$3"
  } >&2
  exit "${refused:-1}"
}

usage() {
  echo "usage: session-links.sh message FILE | commits REVISION... | body | hook" >&2
  exit 2
}

text() { # text WHERE FILE
  found=$(grep -niE -- "$link" "$2")
  case $? in
    0) refuse "$1" "$found" ;;
    1) ;;
    *) exit 2 ;;
  esac
}

hook() {
  refused=2
  local payload call mcp="" cwd="" words word dir dirs
  payload=$(cat)
  # Without jq the raw event still shows a link written in the call.
  call=$(jq -r '.tool_input | .command // tojson' <<<"$payload" 2>/dev/null) || call=$payload
  case "$payload" in
    *'"tool_name":"mcp__'* | *'"tool_name": "mcp__'*) mcp=1 ;;
    *)
      grep -qE "$publishes" <<<"${call//$'\n'/ }" || return 0
      cwd=$(jq -r '.cwd // empty' <<<"$payload" 2>/dev/null)
      ;;
  esac
  found=$(grep -oiE "$anywhere" <<<"$call") && refuse "this command" "$found"
  [ -z "$mcp" ] || return 0
  # From a folder that is gone, files named by their full path are still read.
  [ -z "$cwd" ] || cd "$cwd" 2>/dev/null || true

  # --body-file notes.md, -Fnotes.md, -F body=@notes.md, also after a cd in
  # the command.
  # A quoted or escaped argument is also taken whole, for a name with a space.
  words=$({
    tr -cs '[:alnum:]_./~+-' '\n' <<<"$call" | sed -nE 'p; s/^-[A-Za-z]//p'
    grep -oE "\"[^\"]*\"|'[^']*'" <<<"$call" | sed -E "s/^.//; s/.\$//; s/^[^@]*=@?//"
    grep -oE '([^[:space:]\]|\\.)*\\ ([^[:space:]\]|\\.)*' <<<"$call" |
      sed -nE 's/\\(.)/\1/g; s/^[^@]*=@?//; p; s/^-[A-Za-z]//p'
  } | sort -u)
  dirs=(.)
  while read -r word; do
    word=${word/#\~\//$HOME/}
    [ -d "$word" ] && dirs+=("$word")
  done <<<"$words"
  while read -r word; do
    word=${word/#\~\//$HOME/}
    for dir in "${dirs[@]}"; do
      case "$word" in /*) dir="" ;; *) dir=$dir/ ;; esac
      [ -f "$dir$word" ] || continue
      # This check and its tests have the pattern in them.
      case "$dir$word" in */session-links.sh | */sessionlinks_test.go | */claudereview_test.go) continue ;; esac
      found=$(grep -noiE "$anywhere" "$dir$word") && refuse "$dir$word" "$found"
    done
  done <<<"$words"
  return 0
}

mode=${1:-}
[ $# -eq 0 ] || shift
case "$mode" in
  message)
    [ $# -eq 1 ] || usage
    [ -r "$1" ] || { echo "session-links.sh: cannot read $1" >&2; exit 2; }
    # In the editor, git commit -v puts the diff below the scissors line and
    # takes it out again. Without an editor git tells its hooks GIT_EDITOR=:
    # and what is below that line can stay in the message.
    if [ "${GIT_EDITOR:-}" = : ]; then
      text "the commit message" "$1"
    else
      sed '/^# -* >8 -*$/,$d' "$1" | text "the commit message" - || exit
    fi
    ;;
  body)
    [ $# -eq 0 ] || usage
    text "the pull request description" -
    ;;
  commits)
    [ $# -gt 0 ] || usage
    known=()
    if git cat-file -e "$published^{commit}" 2>/dev/null; then known=("^$published"); fi
    found=$(git log -i -E --grep="$link" --format='  %h %s' ${known[@]+"${known[@]}"} "$@" --) || exit 2
    [ -z "$found" ] || refuse "these commit messages" "$found" \
      "Reword commits you have not pushed yet: git commit --amend for the last one, git rebase for older ones."
    ;;
  hook)
    [ $# -eq 0 ] || usage
    hook
    ;;
  *) usage ;;
esac
