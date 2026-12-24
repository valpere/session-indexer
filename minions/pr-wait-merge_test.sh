#!/usr/bin/env bash
# Fake gh/git on PATH: merge only on green CI, never report a failure as success.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT
fail=0

mkfake() { # check_states merge_rc git_rc
  cat > "$T/gh" <<EOF
#!/usr/bin/env bash
case "\$1 \$2" in
  "pr checks") for s in $1; do printf 'job-failure\t%s\t1m\turl\n' "\$s"; done ;;
  "pr view")   echo abc123 ;;
  "pr merge")  echo "merged \$*" >> "$T/log"; exit $2 ;;
esac
EOF
  printf '#!/usr/bin/env bash\necho "git $1" >> "%s/log"; exit %s\n' "$T" "$3" > "$T/git"
  chmod +x "$T/gh" "$T/git"; : > "$T/log"
}

check() { # name want_rc want_merge(yes|no)
  local rc out merged=no
  out=$(PATH="$T:$PATH" PR_WAIT_SLEEP=0 bash "$HERE/pr-wait-merge.sh" 1 2>&1); rc=$?
  grep -q merged "$T/log" && merged=yes
  if [ "$rc" = "$2" ] && [ "$merged" = "$3" ]; then echo "ok   $1"
  else echo "FAIL $1: rc=$rc (want $2) merged=$merged (want $3)"; echo "$out"; fail=1; fi
}

mkfake "pass skipping" 0 0; check "green CI merges"                 0 yes
mkfake "pass fail"     0 0; check "red CI does not merge"           1 no
mkfake "pass pending"  0 0; check "CI still pending does not merge" 1 no
mkfake "skipping"      0 0; check "nothing passed does not merge"   1 no
mkfake ""              0 0; check "no checks does not merge"        1 no
mkfake "pass"          1 0; check "merge failure is not success"    1 yes
mkfake "pass"          0 1; check "main sync failure is reported"   1 yes
mkfake "pass" 0 0; check "merge succeeds with pinned head"   0 yes
if grep -q -- "--match-head-commit abc123" "$T/log"; then echo "ok   merge is bound to the verified head"
else echo "FAIL merge is not bound to the verified head"; fail=1; fi
printf '#!/usr/bin/env bash\n[ "$2" = view ] && { echo abc; exit 0; }\necho "HTTP 401" >&2; exit 1\n' > "$T/gh"; : > "$T/log"
out=$(PATH="$T:$PATH" PR_WAIT_SLEEP=0 bash "$HERE/pr-wait-merge.sh" 1 2>&1)
if grep -q "HTTP 401" <<<"$out"; then echo "ok   gh error is shown"
else echo "FAIL gh error is hidden"; fail=1; fi
exit $fail
