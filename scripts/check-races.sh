#!/usr/bin/env bash
# Fails when the log of an engine built with -race has a data race in the code of Fuse, or a panic that
# ended the engine: scripts/check-races.sh engine.log
# ergo has races of its own while it starts. They are counted but do not fail the check, because the
# access itself is in ergo and not in Fuse.
set -euo pipefail

awk '
	/^WARNING: DATA RACE/ { inside = 1; report = ""; ours = 0; access = 0 }
	/^panic: / || /^fatal error: / { print; crashes++ }
	!inside { next }
	{ report = report $0 "\n" }
	/(Read|Write|read|write) at 0x/ { access = 1; next }
	# The first function that is not of the standard library is the one that touched the memory.
	access && /^  [a-z0-9.-]+\.[a-z]+\// { if ($0 !~ /^  ergo\.services\//) ours = 1; access = 0 }
	access && /^$/ { ours = 1; access = 0 }
	/^==================$/ {
		inside = 0
		if (ours) { print report; races++ } else ergo++
	}
	END {
		printf "%d data races in Fuse, %d in ergo, %d crashes\n", races, ergo, crashes
		exit (races + crashes > 0)
	}
' "$1"
