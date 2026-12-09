package readmesection

import (
	"strings"
	"testing"
)

type betweenTest struct {
	Name    string
	Doc     string
	Want    string
	WantErr string
}

var betweenTests = []betweenTest{
	{Name: "marked", Doc: "a\n<b>\n\nbody\n\n<e>\nz", Want: "body"},
	{Name: "no begin", Doc: "body\n<e>", WantErr: "missing <b> marker"},
	{Name: "no end", Doc: "<b>\nbody", WantErr: "missing <e> marker"},
	{Name: "end before begin", Doc: "<e>\n<b>\nbody", WantErr: "missing <e> marker"},
	{Name: "empty", Doc: "<b>\n \n<e>", WantErr: "the section between the thing markers is empty"},
}

func TestBetween(t *testing.T) {
	for _, test := range betweenTests {
		t.Run(test.Name, func(t *testing.T) {
			got, err := Between(test.Doc, "<b>", "<e>", "thing")
			if test.WantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.WantErr) {
					t.Fatalf("err = %v, want containing %q", err, test.WantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != test.Want {
				t.Errorf("got %q, want %q", got, test.Want)
			}
		})
	}
}
