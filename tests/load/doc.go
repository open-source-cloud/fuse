// Command load measures how many workflows a set of Fuse replicas can run. It uses the HTTP API and
// /metrics, so it works with any database. `make load-test` starts the stack and runs every case;
// see docs/CAPACITY.md for the method and the last results.
package main
