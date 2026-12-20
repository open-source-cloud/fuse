package mcp

// SetResponseLimit lowers the per-response byte limit for a test and returns a restore func.
func SetResponseLimit(n int64) func() {
	old := responseLimit
	responseLimit = n
	return func() { responseLimit = old }
}
