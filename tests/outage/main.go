// Command outage checks on a real cloud that Fuse loses and repeats no work while its replicas are
// killed and its database goes away, and finds the highest rate that it takes. Its modes:
//
//   - outage supervise: runs ./app server on each replica of the engine. It kills the server when the
//     driver says so and starts it again, and it can cut the way to the database.
//   - outage drive: sends the load, answers the HTTP steps of the workflows, decides who is killed and
//     when, and compares what it saw with what the database holds. /peak starts a load of changing rate.
//   - outage run: runs ./app server with nothing in the way, and tells the driver the CPU it uses.
//   - outage ask PATH: asks the driver, for example /report.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: outage supervise|drive|run|ask PATH")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "supervise":
		supervise()
	case "drive":
		drive()
	case "run":
		run1()
	case "ask":
		_, key := database()
		fmt.Println(string(tell(key, os.Args[2])))
	}
}

// database returns the URL of the database and the key of the API. Both sides derive the key from the
// user of the database, so that it is written nowhere.
func database() (*url.URL, string) {
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Host == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is missing or invalid")
		os.Exit(2)
	}
	sum := sha256.Sum256([]byte("outage " + u.User.String()))
	return u, hex.EncodeToString(sum[:])
}
