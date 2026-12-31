#!/usr/bin/env bash
# Checks the model of the database switch. Every protection is also left out
# once, and then the check has to fail: a check that can't fail proves nothing.
#   check.sh       one attempt with two workers, and two attempts with one
#   check.sh full  also two attempts with two workers, which can take hours
set -euo pipefail
cd "$(dirname "$0")"
jar=../../bin/tla2tools.jar
sum=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
if [ ! -f $jar ]; then
	mkdir -p ../../bin
	curl -fsSL -o $jar.part https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
	mv $jar.part $jar
fi
echo "$sum  $jar" | shasum -a 256 -c - >/dev/null || { echo "$jar is not the expected file" >&2; exit 1; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# run NAME MODULE WORKERS ATTEMPTS WRITES THREADS [PROTECTION...]
run() {
	local d="$tmp/$1" module=$2 workers=w1 attempts=$4 writes=$5 threads=$6 without
	[ "$3" = 1 ] || workers="w1, w2"
	shift 6
	without=$(printf ', "%s"' "$@")
	[ $# -gt 0 ] || without=", "
	mkdir "$d"
	cp ./*.tla "$d"
	cat > "$d/$module.cfg" <<-CFG
		CONSTANTS
		  Proxies = {p1}
		  Workers = {$workers}
		  Limit = 2
		  CommitIn = 1
		  Attempts = $attempts
		  Writes = $writes
		  Without = {${without#, }}
		CHECK_DEADLOCK FALSE
	CFG
	if [ "$module" = Switch ]; then
		printf 'SPECIFICATION Spec\nINVARIANTS NothingLost OneInUse\nSYMMETRY Same\n' >> "$d/$module.cfg"
	else
		printf 'SPECIFICATION CalmSpec\nPROPERTY AlwaysSettles\n' >> "$d/$module.cfg"
	fi
	(cd "$d" && java -XX:+UseParallelGC -Xmx${MEMORY:-4g} -Djava.io.tmpdir="$d" -cp "$OLDPWD/$jar" tlc2.TLC -workers "$threads" -nowarning -metadir "$d/meta" "$module.tla") > "$d.log" 2>&1
}

# holds and fails report what the model says in plain words.
holds() {
	if run "$@"; then
		echo "ok    $1: $(grep -oE '[0-9]+ distinct states' "$tmp/$1.log" | tail -1)"
	else
		tail -80 "$tmp/$1.log"
		echo "FAIL  $1"
		return 1
	fi
}
fails() {
	run "$@" && { echo "FAIL  $1: nothing went wrong without this protection"; return 1; }
	grep -qE 'Invariant NothingLost is violated|Temporal properties were violated' "$tmp/$1.log" || { tail -30 "$tmp/$1.log"; return 1; }
	echo "ok    $1: the check notices"
}

pids=()
fails without-the-marker Switch 2 1 1 1 marker & pids+=($!)
fails without-the-time-limits Switch 2 1 1 1 expiry deadline & pids+=($!)
fails without-the-order-of-commands Switch 2 2 1 2 order & pids+=($!)
fails without-the-repair-after-a-failed-undo Settles 2 1 0 2 restore & pids+=($!)
bad=0
for p in "${pids[@]}"; do wait "$p" || bad=1; done
threads=$(getconf _NPROCESSORS_ONLN)
holds always-settles Settles 2 1 0 "$threads" || bad=1
holds nothing-is-lost-in-one-attempt Switch 2 1 1 "$threads" || bad=1
holds nothing-is-lost-in-two-attempts Switch 1 2 1 "$threads" || bad=1
[ "${1:-}" != full ] || holds nothing-is-lost-with-everything Switch 2 2 1 "$threads" || bad=1
exit $bad
