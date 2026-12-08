package approve

// IssueMessages flattens a layer's error into its individual messages. A layer's load wraps its
// errors in the file's path, and IssueMessages descends past that wrapper, so each returned string is
// one problem without the path the caller already shows as the layer header.
//
// A problem keeps its own wrapping. A rule's "line N:" prefix is part of the message.
func IssueMessages(err error) []string {
	switch e := err.(type) {
	case nil:
		return nil
	case *layerError:
		return IssueMessages(e.Err)
	case *LayerReadError:
		return IssueMessages(e.Err)
	case interface{ Unwrap() []error }:
		var out []string
		for _, inner := range e.Unwrap() {
			out = append(out, IssueMessages(inner)...)
		}

		return out
	}

	return []string{err.Error()}
}
