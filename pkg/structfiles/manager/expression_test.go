package manager

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type expressionTest struct {
	Name  string
	Apply func(m *Manager) error
	Want  map[string][]string
}

// expressionTests covers the variables that the structfiles flags document for their expressions.
var expressionTests = []expressionTest{
	{
		Name:  "filter in by source name",
		Apply: func(m *Manager) error { return m.Filter(`source.name == "x.yaml"`, true) },
		Want:  map[string][]string{"all": {"c", "a"}},
	},
	{
		Name:  "filter out by source index",
		Apply: func(m *Manager) error { return m.Filter(`source.index == 0`, false) },
		Want:  map[string][]string{"all": {"a"}},
	},
	{
		Name:  "group by source name",
		Apply: func(m *Manager) error { return m.GroupBy(`source.name`) },
		Want:  map[string][]string{"x.yaml": {"c", "a"}, "y.yaml": {"b"}},
	},
	{
		Name:  "sort by source",
		Apply: func(m *Manager) error { return m.SortBy(`a.source.name > b.source.name`) },
		Want:  map[string][]string{"all": {"b", "c", "a"}},
	},
	{
		Name:  "sort by index descending",
		Apply: func(m *Manager) error { return m.SortBy(`a.index > b.index`) },
		Want:  map[string][]string{"all": {"b", "a", "c"}},
	},
	{
		Name:  "sort by func on index",
		Apply: func(m *Manager) error { return m.SortByFunc(`index`, true) },
		Want:  map[string][]string{"all": {"b", "a", "c"}},
	},
}

func TestExpressionVariables(t *testing.T) {
	for _, test := range expressionTests {
		t.Run(test.Name, func(t *testing.T) {
			m := New()
			m.Groups = []*DocumentGroup{{
				Name: "all",
				Documents: []*DocumentInfo{
					newNamedDocument("c", "x.yaml", 0),
					newNamedDocument("a", "x.yaml", 1),
					newNamedDocument("b", "y.yaml", 0),
				},
			}}

			require.NoError(t, test.Apply(m))

			got := map[string][]string{}
			for _, g := range m.Groups {
				for _, di := range g.Documents {
					doc := (*di.Document).(map[string]any)
					got[g.Name] = append(got[g.Name], doc["name"].(string))
				}
			}
			assert.Equal(t, test.Want, got)
		})
	}
}

func newNamedDocument(name, src string, index int) *DocumentInfo {
	doc := Document(map[string]any{"name": name})
	return &DocumentInfo{SrcName: src, SrcIndex: index, Document: &doc}
}
