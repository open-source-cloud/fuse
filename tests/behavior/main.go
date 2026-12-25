// Behavior writes what a run of the tests says about the promises of Fuse, as a table in Markdown. It
// reads the files that `go test -json` or gotestsum --jsonfile wrote:
//
//	go run ./tests/behavior reports/*.json
//
// The table is for people. The tests themselves fail the run.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type outcome int

const (
	notRun outcome = iota
	skipped
	passed
	failed
)

// event is one line of `go test -json`.
type event struct {
	Action, Test string
}

// read adds the results of the tests in a report. A test that ran more than once, for example on two
// databases, has its worst result, but one that was only skipped in one place counts where it ran.
func read(report io.Reader, results map[string]outcome) error {
	lines := bufio.NewScanner(report)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		var e event
		if json.Unmarshal(lines.Bytes(), &e) != nil || e.Test == "" || strings.Contains(e.Test, "/") {
			continue
		}
		got := map[string]outcome{"skip": skipped, "pass": passed, "fail": failed}[e.Action]
		results[e.Test] = max(results[e.Test], got)
	}
	return lines.Err()
}

const (
	brokenPromise = "**BROKEN**"
	nothingRan    = "not tested in this run"
	noTest        = "no test"
)

// verdict joins the results of the tests of a promise.
func verdict(p *promise, results map[string]outcome) string {
	if len(p.tests) == 0 {
		return noTest
	}
	count := map[outcome]int{}
	for _, name := range p.tests {
		count[results[name]]++
	}
	switch {
	case count[failed] > 0:
		return brokenPromise
	case count[passed] == len(p.tests):
		return "holds"
	case count[passed] > 0:
		return fmt.Sprintf("holds, %d of %d tests ran", count[passed], len(p.tests))
	default:
		return nothingRan
	}
}

func write(w io.Writer, results map[string]outcome) error {
	var tables, gaps strings.Builder
	held, broken, elsewhere := 0, 0, 0
	for _, a := range catalog {
		var rows strings.Builder
		for i := range a.promises {
			p := &a.promises[i]
			switch v := verdict(p, results); v {
			case nothingRan:
				elsewhere++
			case noTest:
				fmt.Fprintf(&gaps, "| %s | %s |\n", p.text, p.missing)
			default:
				if v == brokenPromise {
					broken++
				} else {
					held++
				}
				fmt.Fprintf(&rows, "| %s | %s |\n", p.text, v)
			}
		}
		if rows.Len() > 0 {
			fmt.Fprintf(&tables, "\n### %s\n\n| What Fuse promises | This run |\n| --- | --- |\n%s", a.name, rows.String())
		}
	}
	_, err := fmt.Fprintf(w, "## What Fuse promises\n\n%d promises hold, %d are broken, %d were not tested in this run because other workflows do it.\n%s"+
		"\n### No test yet\n\n| What | Why |\n| --- | --- |\n%s", held, broken, elsewhere, tables.String(), gaps.String())
	return err
}

func run(files []string, w io.Writer) error {
	results := map[string]outcome{}
	for _, name := range files {
		f, err := os.Open(name) //nolint:gosec // the reports are named on the command line
		if err != nil {
			return err
		}
		err = read(f, results)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return write(w, results)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
