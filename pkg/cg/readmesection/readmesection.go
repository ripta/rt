// Package readmesection extracts a marked section of the README that the binary embeds.
package readmesection

import (
	"fmt"
	"strings"
)

// Between returns the part of doc between the begin and end markers, trimmed. A missing marker, an
// end before its begin, or an empty section is an error, so a command built on it never prints
// nothing. The name says what the markers delimit and appears in the empty-section error.
func Between(doc, begin, end, name string) (string, error) {
	start := strings.Index(doc, begin)
	if start < 0 {
		return "", fmt.Errorf("missing %s marker", begin)
	}

	rest := doc[start+len(begin):]

	stop := strings.Index(rest, end)
	if stop < 0 {
		return "", fmt.Errorf("missing %s marker", end)
	}

	section := strings.TrimSpace(rest[:stop])
	if section == "" {
		return "", fmt.Errorf("the section between the %s markers is empty", name)
	}
	return section, nil
}
