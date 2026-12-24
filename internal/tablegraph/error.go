package tablegraph

// Error is an error of a table with a code clients can check, under extensions.code.
type Error struct {
	Code    string
	Message string
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// Extensions returns what the answer says besides the message.
func (e *Error) Extensions() map[string]any { return map[string]any{"code": e.Code} }
