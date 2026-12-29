#!/usr/bin/env bash
# claude-review.sh prepare|post|failed
#
# The steps of .github/workflows/claude-review-run.yml around the review itself.
# Rules: primitives/tools/claudereview.
#
# prepare writes the pull request into $OUT as text for the reviewer to read:
#   description.txt  the title and description
#   diff.patch       the diff, each line that can take a comment numbered, and
#                    the rest of a long line on lines of its own that start with ~
#   files.txt        where each file starts in diff.patch
#   earlier.txt      line comments by bots and maintainers, each after the ID of
#                    the comment that opened its thread
#   previous.txt     the summary comment of the last review
#   rules.txt        the registry's review questions for the changed files, after
#                    a line that says so if the checkout has the merged change in it
#   sites.txt        matched where-selector sites from the pull request head
#                    (untrusted review material, kept out of rules.txt)
#   lines.tsv        path and number of every line that can take a comment, and
#                    its row in diff.patch, once for each row of a long line
#   parts.json       the line ranges of diff.patch that one session each reads
# It prints head=<sha>, the commit the diff was taken from, fork=<bool> and
# parts=<parts.json>.
#
# post joins the sessions' answers, $OUT/review-<part>.json, into one review and
# posts it on commit $HEAD_SHA: a review that opens a thread for each new must-fix
# finding, the pull request's one summary comment, which every review rewrites,
# and the commit's check.
# FORK is prepare's, BOT is the login that posts.
#
# failed says in the summary comment and in the check that the run at $RUN did
# not finish. The check is that of $HEAD_SHA or, if the run did not get that
# far, of the pull request's latest commit.
set -euo pipefail

: "${REPO:?set REPO to owner/name}" "${PR:?set PR to the pull request number}"
OUT="${OUT:-pr-review}"
# The most of diff.patch one session gets, in characters.
PART_SIZE="${PART_SIZE:-150000}"
# GitHub refuses a comment over 65536 characters. A long review loses the end of
# its nits or its list of unread files, not the whole comment.
COMMENT_SIZE=60000
# shellcheck disable=SC2016
CLIP='def clip($max): if length > $max then .[:$max] + "\n\nThe rest does not fit in one comment." else . end;'
SUMMARY="<!-- gofastr-agent-review summary -->"
# Keeps the reviewer's text from opening something that hides what follows it.
TEXT='def text: gsub("<(?=[!?]|/?(details|summary)\\b)"; "&lt;"; "i");'

head_now() {
  gh api "repos/$REPO/pulls/$PR" --jq .head.sha
}

prepare() {
  mkdir -p "$OUT"
  gh api "repos/$REPO/pulls/$PR" >"$OUT/pull.json"
  local base fork merged from
  base=$(jq -r .base.ref "$OUT/pull.json")
  merged=$(jq -r 'if .merged then .merge_commit_sha else "" end' "$OUT/pull.json")
  fork=$(jq -r '.head.repo.full_name != .base.repo.full_name' "$OUT/pull.json")
  jq -r '"\(.title)\n\n\(.body // "")"' "$OUT/pull.json" >"$OUT/description.txt"
  rm "$OUT/pull.json"
  gh api --paginate "repos/$REPO/pulls/$PR/comments" --jq \
    '.[] | select(.user.type == "Bot" or (.author_association | IN("OWNER", "MEMBER", "COLLABORATOR")))
      | "\(.in_reply_to_id // .id) \(.path):\(.line // .original_line // "?") \(.user.login): \(.body
        | gsub("<[^>]*>|!\\[[^]]*\\]\\([^)]*\\)"; " ") | gsub("\\s+"; " ") | ltrimstr(" ") | .[0:500])"' \
    >"$OUT/earlier.txt"
  gh api --paginate "repos/$REPO/issues/$PR/comments" --jq \
    '.[] | select(.user.type == "Bot" and (.body | startswith("'"$SUMMARY"'"))) | .body' >"$OUT/previous.txt"

  from=${merged:-refs/heads/$base}
  git fetch --quiet --no-tags origin \
    "+$from:refs/claude-review/base" \
    "+refs/pull/$PR/head:refs/claude-review/head"
  if [ -n "$merged" ]; then
    git update-ref refs/claude-review/base "$merged^1"
  fi
  # The label comes after the last edit of the description, which CI may not have seen.
  "$(dirname "$0")/session-links.sh" body <"$OUT/description.txt"
  "$(dirname "$0")/session-links.sh" commits refs/claude-review/base..refs/claude-review/head
  : >"$OUT/files.txt"
  : >"$OUT/lines.tsv"
  git -c core.quotePath=false diff --no-color --no-ext-diff --no-textconv --find-renames \
    refs/claude-review/base...refs/claude-review/head |
    LC_ALL=C awk -v files="$OUT/files.txt" -v lines="$OUT/lines.tsv" -v width=1500 '
      # Wraps between characters: a byte from \200 to \277 is inside one, and none
      # has more than three. A run of them in a file that is not UTF-8 is cut anywhere.
      function show(prefix, at, end, size) {
        size = length($0)
        for (at = 1; size - at >= width; at = end) {
          for (end = at + width; end > at + width - 3 && substr($0, end, 1) ~ /[\200-\277]/; end--);
          print prefix substr($0, at, end - at)
          prefix = "     ~ "
          out++
        }
        print prefix substr($0, at)
        out++
      }
      /^diff --git / { hunk = 0; path = ""; print out + 1 "\t" substr($0, 12) > files; print; out++; next }
      /^@@ / { hunk = 1; split($3, start, ","); n = substr(start[1], 2) + 0; print; out++; next }
      !hunk && /^\+\+\+ b\// { path = substr($0, 7); sub(/\t$/, "", path) }
      !hunk { print; out++; next }
      /^[-\\]/ { show("       "); next }
      { row = out; show(sprintf("%6d ", n)); if (path != "") while (row++ < out) print path "\t" n "\t" row > lines; n++ }
    ' >"$OUT/diff.patch"
  if [ ! -s "$OUT/files.txt" ]; then
    echo "pull request $PR changes nothing against $base, so there is nothing to review" >&2
    exit 1
  fi

  # A part ends where a file does if it is nearly full there, else at any line.
  LC_ALL=C awk -v max="$PART_SIZE" '
    size && (size + length($0) >= max || (size > max * 3 / 4 && /^diff --git /)) { print from + 1, NR - 1; from = NR - 1; size = 0 }
    { size += length($0) + 1 }
    END { print from + 1, NR }
  ' "$OUT/diff.patch" |
    jq -Rnc '[inputs | split(" ") | map(tonumber)] | to_entries | map({part: (.key + 1), from: .value[0], to: .value[1]})' \
      >"$OUT/parts.json"

  : >"$OUT/rules.txt"
  : >"$OUT/sites.txt"
  if [ -n "$merged" ] && git merge-base --is-ancestor "$merged" HEAD; then
    echo "This pull request is merged already: the checkout here is not from before the change, it has the change in it." >"$OUT/rules.txt"
  fi
  # This checkout's tool and registry, reading changed file contents from the PR head without checking them out.
  # Trusted registry questions go to rules.txt; PR-derived site lines go to untrusted sites.txt with control bytes scrubbed.
  local judge_json
  judge_json=$(mktemp)
  if ! git diff --name-only -z --no-renames refs/claude-review/base...refs/claude-review/head |
    xargs -0 printf './%s\0' |
    xargs -0 go run ./cmd/primitives judge --json --ref refs/claude-review/head >"$judge_json"; then
    rm -f "$judge_json"
    return 1
  fi
  jq -rs 'add // [] | unique_by([.primitive, .invariant])[]
    | "\(.primitive)/\(.invariant)\n  rule: \(.rule)\n  ask:  \(.question)"' "$judge_json" >>"$OUT/rules.txt"
  jq -rs 'def clean: gsub("[[:cntrl:]]+"; " ");
    add // [] | group_by([.primitive, .invariant])[]
    | {primitive: .[0].primitive, invariant: .[0].invariant,
       sites: ([.[].sites // [] | .[]] | unique_by([.file, .line, .func, .snippet]))}
    | select((.sites | length) > 0)
    | "\(.primitive)/\(.invariant)\n"
      + (.sites | map("  site: \(.file | clean):\(.line)"
        + (if (.func // "") != "" then " (\(.func | clean))" else "" end)
        + ": \(.snippet | clean)") | join("\n"))' "$judge_json" >>"$OUT/sites.txt"
  rm -f "$judge_json"

  echo "head=$(git rev-parse refs/claude-review/head)"
  echo "fork=$fork"
  echo "parts=$(cat "$OUT/parts.json")"
}

# joined prints the answers of all parts as one review. It fails without an
# answer for each part, so that nothing unread is approved. The Read tool numbers
# the rows of diff.patch, and a session may give that number for the line's own:
# if the file has no such line in the diff, the row says which line is meant.
joined() {
  local parts part answers=()
  parts=$(jq length "$OUT/parts.json")
  for ((part = 1; part <= parts; part++)); do
    if [ ! -s "$OUT/review-$part.json" ]; then
      echo "the review of part $part of $parts is missing or came back empty" >&2
      return 1
    fi
    answers+=("$OUT/review-$part.json")
  done
  jq -s --rawfile lines "$OUT/lines.tsv" '
    [$lines | split("\n")[] | select(. != "") | split("\t")] as $rows
    | INDEX($rows[]; "\(.[0])\t\(.[1])") as $commentable
    | INDEX($rows[]; "\(.[0])\t\(.[2])") as $at_row
    | max_by({low: 0, medium: 1, high: 2}[.risk]) as $riskiest
    | min_by(.confidence) as $weakest
    | {
        risk: $riskiest.risk, risk_why: $riskiest.risk_why,
        confidence: $weakest.confidence, confidence_why: $weakest.confidence_why,
        summary: (if length == 1 then .[0].summary else map("- " + (.summary | gsub("\\s+"; " "))) | join("\n") end),
        findings: map(.findings[] | "\(.path)\t\(.line)" as $at
          | if $commentable | has($at) then . else .line = ($at_row[$at][1] // .line | tonumber) end),
        unread: (map(.unread[]) | unique)
      }' "${answers[@]:?the diff has no parts}"
}

# send METHOD PATH [gh api flags] sends the JSON on stdin.
send() {
  gh api --method "$1" "$2" --input - "${@:3}"
}

# own ISSUE MARKER prints this app's comment on the issue that starts with
# MARKER, as JSON, or nothing.
own() {
  gh api --paginate "repos/$REPO/issues/$1/comments?per_page=100" |
    jq -cs --arg bot "$BOT" --arg marker "$2" \
      'add | map(select(.user.login == $bot and (.body | startswith($marker))))[0] // empty'
}

# save ISSUE COMMENT BODY writes a comment on the issue, over COMMENT, which own
# printed, if there is one. It prints the comment's address.
save() {
  local path="repos/$REPO/issues/$1/comments" method=POST
  if [ -n "$2" ]; then
    path="repos/$REPO/issues/comments/$(jq .id <<<"$2")" method=PATCH
  fi
  # Not as an argument: Linux takes at most 128 KB in one.
  printf '%s' "$3" | jq -Rs '{body: .}' | send "$method" "$path" --jq .html_url
}

# nits_issue prints the number of the oldest open "Review nits" issue, if any.
nits_issue() {
  gh api --method GET "repos/$REPO/issues" -f state=open -f "creator=$BOT" -f per_page=100 \
    --jq 'map(select(.title == "Review nits" and .pull_request == null) | .number) | min // empty'
}

# file_nits keeps this pull request's comment on the open "Review nits" issue
# in step with the checklist on stdin, and prints the issue's number. One comment
# per pull request: two reviews that end together never edit the same text.
file_nits() {
  local list marker="<!-- nits of pull request $PR -->" issue made comment=""
  list=$(jq -Rrs --argjson max "$COMMENT_SIZE" "$CLIP"' clip($max)')
  issue=$(nits_issue)
  if [ -n "$issue" ]; then
    comment=$(own "$issue" "$marker")
  fi
  if [ -z "$list" ]; then
    if [ -n "$comment" ]; then
      send DELETE "repos/$REPO/issues/comments/$(jq .id <<<"$comment")" --silent <<<'{}' >&2
    fi
    return
  fi
  if [ -z "$issue" ]; then
    made=$(jq -n '{title: "Review nits", body: "Small points from reviews that did not hold up a merge, one comment per pull request.\n\nFix a batch in one pull request: check that each still applies, tick it, and close this issue. The next nit opens a new one."}' |
      send POST "repos/$REPO/issues" --jq .number)
    # Another pull request's review may have opened one meanwhile. Both keep the older.
    issue=$(nits_issue) || issue=$made
    if [ "${issue:-$made}" -lt "$made" ]; then
      send PATCH "repos/$REPO/issues/$made" --silent <<<'{"state": "closed"}' >&2
    else
      issue=$made
    fi
  fi
  save "$issue" "$comment" "$marker"$'\n'"From #$PR:"$'\n\n'"$list" >&2
  echo "$issue"
}

# check STATE WHY URL sets the check on the reviewed commit.
check() {
  jq -n --arg context "GoFastr Agent Review" --arg state "$1" --arg description "$2" --arg target_url "$3" '$ARGS.named' |
    send POST "repos/$REPO/statuses/$HEAD_SHA" --silent
}

post() {
  : "${HEAD_SHA:?set HEAD_SHA to the reviewed commit}"
  : "${FORK:?set FORK to true or false}" "${BOT:?set BOT to the login that posts}"
  local answer nits nits_issue="" now verdict event review threads old body url state=failure
  answer=$(joined)
  nits=$(jq -r "$TEXT"' .findings[] | select(.severity == "nit")
    | "- [ ] **\(.title)**: `\(.path):\(.line)` \(.body)" | gsub("\\s+"; " ") | text' <<<"$answer")
  if [ "$FORK" = false ]; then
    # A second process, so that a failure stops it there and the nits go in the summary.
    nits_issue=$(printf '%s' "$nits" | bash "$0" file-nits) || nits_issue=""
  fi
  now=$(head_now)

  verdict=$(jq --rawfile lines "$OUT/lines.tsv" --rawfile earlier "$OUT/earlier.txt" \
    --arg head "$HEAD_SHA" --arg now "$now" --arg fork "$FORK" '
    INDEX($lines | split("\n")[] | split("\t")[:2] | join("\t"); .) as $commentable
    | INDEX($earlier | split("\n")[] | split(" ")[0]; .) as $threads
    | .must = (.findings | map(select(.severity != "nit")
        | .known = (.earlier as $id | $threads | has("\($id)"))
        | .inline = (.known == false and ("\(.path)\t\(.line)" as $at | $commentable | has($at)))))
    | (if $fork != "false" then ["COMMENT", "A fork\u0027s pull request is not approved"]
       elif .must != [] then ["REQUEST_CHANGES", "Changes requested"]
       elif .unread != [] then ["COMMENT", "Not every file was read"]
       elif $now != $head then ["COMMENT", "New commits arrived during the review"]
       else ["APPROVE", "Approved"] end) as [$event, $why]
    | . + {$event, $why}
    | if .must != [] or .unread != [] then .confidence = ([.confidence, 3] | min) else . end' <<<"$answer")
  event=$(jq -r .event <<<"$verdict")

  review=$(jq --arg head "$HEAD_SHA" '{
      commit_id: $head,
      event,
      body: (if .event == "APPROVE" then "" else "\(.why). The summary comment has the overview." end),
      comments: [.must[] | select(.inline) | {path, line, side: "RIGHT", body: "**\(.title)**\n\n\(.body)"}]
    }' <<<"$verdict" | send POST "repos/$REPO/pulls/$PR/reviews" --jq .id)
  # Without them the summary names the lines and does not link to the threads.
  # The review's own list of its comments has no line numbers.
  threads=$(gh api --paginate "repos/$REPO/pulls/$PR/comments?per_page=100" --jq \
    '.[] | select(.pull_request_review_id == '"$review"') | {path, line: .original_line, body: .body[:500], html_url}' |
    jq -s .) || threads="[]"

  old=$(own "$PR" "$SUMMARY")
  body=$(jq -r --slurpfile threads <(printf '%s' "$threads") --rawfile old <(printf '%s' "$old") \
    --rawfile nits <(printf '%s' "$nits") --arg marker "$SUMMARY" --argjson max "$COMMENT_SIZE" \
    --arg nits_issue "$nits_issue" --arg head "$HEAD_SHA" --arg pull "https://github.com/$REPO/pull/$PR" "$TEXT$CLIP"'
    def item: . as $f
      | "`\(.path):\(.line)`" as $at
      | ($threads[0] | map(select(.path == $f.path and .line == $f.line and (.body | startswith("**\($f.title)**"))))[0].html_url) as $thread
      | "**\(.title)**: " + (
          if .known then "[\($at)](\($pull)#discussion_r\(.earlier)), reported before"
          elif .inline | not then "\($at)\n\n\(.body)" | gsub("\n(?=[^\n])"; "\n   ")
          elif $thread then "[\($at)](\($thread))"
          else $at end);
    (($old | fromjson? | .body | capture("<sub>Review (?<n>[0-9]+),").n | tonumber) // 0) as $before
    | [
        "### Risk: \(.risk)", .risk_why,
        "### Confidence: \(.confidence)/5", .confidence_why,
        "### Summary", (.summary | clip($max / 3)),
        (if .must != [] then "### Must be fixed", (.must | to_entries | map("\(.key + 1). \(.value | item)") | join("\n")) else empty end),
        (if $nits == "" then empty
         elif $nits_issue != "" then "### Nits", "\(.findings | map(select(.severity == "nit")) | length), listed in #\($nits_issue). They do not hold up this pull request."
         else "### Nits", ($nits | gsub("(?m)^- \\[ \\] "; "- ")) end),
        (if .unread != [] then "### Not read", (.unread | map("- `\(.)`") | join("\n")) else empty end)
      ] as $sections
    | "\($marker)\n" + ($sections | join("\n\n") | text | clip($max))
      + "\n\n<sub>Review \($before + 1), of commit \($head): \(.why)</sub>"' <<<"$verdict")
  url=$(save "$PR" "$old" "$body")
  echo "$url"

  if [ "$event" = APPROVE ]; then
    state=success
  fi
  check "$state" "$(jq -r .why <<<"$verdict")" "$url"
  if [ "$event" = REQUEST_CHANGES ]; then
    send POST "repos/$REPO/issues/$PR/labels" --silent <<<'{"labels": ["changes-needed"]}'
  fi
}

failed() {
  : "${RUN:?set RUN to the address of the run}" "${BOT:?set BOT to the login that posts}"
  local old body
  HEAD_SHA=${HEAD_SHA:-$(head_now)}
  check error "The review did not finish" "$RUN"
  old=$(own "$PR" "$SUMMARY")
  body=$(jq -nr --arg old "$old" --arg marker "$SUMMARY" --arg run "$RUN" '
    (($old | fromjson? | .body | ltrimstr($marker) | sub("^\n> The latest review [^\n]*\n"; "")) // "") as $last
    | "\($marker)\n> The latest review did not finish: [the run](\($run)).\n\($last)"')
  save "$PR" "$old" "$body"
}

case "${1:-}" in
prepare | post | failed) "$1" ;;
file-nits) file_nits ;;
*)
  echo "usage: claude-review.sh prepare|post|failed" >&2
  exit 2
  ;;
esac
