package names

// NameError indicates a parse or constraint error.
type NameError struct {
	text string
}

// Error describes the issue.
func (err NameError) Error() string {
	return err.text
}
