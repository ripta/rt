package mcp

import (
	"context"
	"errors"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// note is the wire shape for a single note. It aliases the store's record type
// so the MCP response and the `cg note` CLI stay identical.
type note = model.Note

// noteAddOutput is the result shape for `cg_note_add`: the stored note's fields, plus new_keys and
// keys_in_use when the note introduced a key.
type noteAddOutput = model.AddedNote

// noteAddInput is the argument shape for `cg_note_add`. Message is required; the
// store enforces the message and keys size bounds.
type noteAddInput struct {
	Message string            `json:"message" jsonschema:"note message body; required and non-empty"`
	Keys    map[string]string `json:"keys,omitempty" jsonschema:"optional string tags for later filtering, e.g. {\"run\": \"4KQ2ZP\"}; prefer the recommended keys in the tool description, and check cg_note_keys before coining a new one"`
}

// noteListInput is the argument shape for `cg_note_list`.
type noteListInput struct {
	Key         string  `json:"key,omitempty" jsonschema:"keep only notes carrying this key"`
	Value       *string `json:"value,omitempty" jsonschema:"require this exact value: under key when key is set, and under any key otherwise; mutually exclusive with value_prefix"`
	ValuePrefix *string `json:"value_prefix,omitempty" jsonschema:"require a value that starts with this non-empty prefix: under key when key is set, and under any key otherwise; mutually exclusive with value"`
	Limit       int     `json:"limit,omitempty" jsonschema:"maximum number of notes to return; default 20, max 1000"`
}

// noteListOutput is the result shape for `cg_note_list` and `cg_note_grep`. Both
// return whole notes newest-first.
type noteListOutput struct {
	Notes []note `json:"notes"`
}

// noteKeysInput is the argument shape for `cg_note_keys`. The tool takes no arguments.
type noteKeysInput struct{}

// noteKeysOutput is the result shape for `cg_note_keys`.
type noteKeysOutput struct {
	Keys []model.NoteKeyCount `json:"keys"`
}

// noteDeleteInput is the argument shape for `cg_note_delete`.
type noteDeleteInput struct {
	ID string `json:"id" jsonschema:"note ID to delete"`
}

// noteDeleteOutput is the result shape for `cg_note_delete`.
type noteDeleteOutput struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

// noteGrepInput is the argument shape for `cg_note_grep`. Exactly one of text or
// pattern must be set: text is a fixed-string substring search, pattern is an
// RE2 regex.
type noteGrepInput struct {
	Text            string `json:"text,omitempty" jsonschema:"fixed-string substring to match; mutually exclusive with pattern"`
	Pattern         string `json:"pattern,omitempty" jsonschema:"RE2 regular expression to match; mutually exclusive with text"`
	CaseInsensitive bool   `json:"case_insensitive,omitempty" jsonschema:"fold case when matching"`
}

func registerNotes(s *mcpsdk.Server) {
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_note_add",
		Description: "Record a free-form note that outlives a single tool call. The message is required. Optional keys are string tags for later filtering, e.g. {\"run\": \"4KQ2ZP\"}. " + model.NoteKeyGuidance + " Returns the stored note with its ID. When the note carries a key that no other note carries, the response also has new_keys, and keys_in_use with up to 20 of the most used keys and their note counts. A new key that names the same fact as a key in use hides this note from a filter on that key, so delete the note and add it again under the key in use. Notes are visible to the `cg note` shell subcommands and vice versa.",
	}, handleNoteAdd)
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_note_list",
		Description: "List notes newest-first by creation time. Optional key filters to notes carrying that key. Optional value requires that exact value, and value_prefix requires a value that starts with the prefix; each tests the value under key when key is set, and the value under any key otherwise. Writers do not always agree on a key name, so when a key filter returns nothing, search by value alone before trusting the empty result. Limit defaults to 20 and caps at 1000.",
	}, handleNoteList)
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_note_keys",
		Description: "List every key that a note carries, with the number of notes that carry it, most used first. Check it before coining a key for cg_note_add, so two writers do not name one fact differently. " + model.NoteKeyGuidance,
	}, handleNoteKeys)
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_note_delete",
		Description: "Delete a note by ID. Returns an error if no note with that ID exists.",
	}, handleNoteDelete)
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_note_grep",
		Description: "Search note message bodies and return whole matching notes newest-first. Supply exactly one of text (fixed string) or pattern (RE2 regex). Supports case_insensitive. Key filtering lives on cg_note_list, not here.",
	}, handleNoteGrep)
}

func handleNoteAdd(_ context.Context, _ *mcpsdk.CallToolRequest, in noteAddInput) (*mcpsdk.CallToolResult, noteAddOutput, error) {
	n, err := model.AddNote(in.Message, in.Keys)
	if err != nil {
		return nil, noteAddOutput{}, err
	}
	return nil, *n, nil
}

func handleNoteKeys(_ context.Context, _ *mcpsdk.CallToolRequest, _ noteKeysInput) (*mcpsdk.CallToolResult, noteKeysOutput, error) {
	keys, err := model.ListNoteKeys()
	if err != nil {
		return nil, noteKeysOutput{}, err
	}
	return nil, noteKeysOutput{Keys: keys}, nil
}

func handleNoteList(_ context.Context, _ *mcpsdk.CallToolRequest, in noteListInput) (*mcpsdk.CallToolResult, noteListOutput, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	opts := model.ListNoteOptions{Key: in.Key, Limit: limit}
	if in.Value != nil {
		opts.HasValue = true
		opts.Value = *in.Value
	}
	if in.ValuePrefix != nil {
		// An empty prefix matches every value, so it would pass for a filter while filtering nothing.
		if *in.ValuePrefix == "" {
			return nil, noteListOutput{}, errors.New("value_prefix must not be empty; set key alone to match any value")
		}
		opts.ValuePrefix = *in.ValuePrefix
	}

	notes, err := model.ListNotes(opts)
	if err != nil {
		return nil, noteListOutput{}, err
	}
	if notes == nil {
		notes = []note{}
	}
	return nil, noteListOutput{Notes: notes}, nil
}

func handleNoteDelete(_ context.Context, _ *mcpsdk.CallToolRequest, in noteDeleteInput) (*mcpsdk.CallToolResult, noteDeleteOutput, error) {
	// model.DeleteNote joins the ID into a path with no sanitization, so validate
	// the untrusted ID before it reaches the filesystem.
	if !model.IsValidRunID(in.ID) {
		return nil, noteDeleteOutput{}, fmt.Errorf("invalid note id: %s", in.ID)
	}

	if err := model.DeleteNote(in.ID); err != nil {
		if errors.Is(err, model.ErrUnknownNoteID) {
			return nil, noteDeleteOutput{}, fmt.Errorf("unknown note id: %s", in.ID)
		}
		return nil, noteDeleteOutput{}, err
	}
	return nil, noteDeleteOutput{ID: in.ID, Deleted: true}, nil
}

func handleNoteGrep(_ context.Context, _ *mcpsdk.CallToolRequest, in noteGrepInput) (*mcpsdk.CallToolResult, noteListOutput, error) {
	notes, err := model.GrepNotes(model.GrepNoteOptions{
		Text:            in.Text,
		Pattern:         in.Pattern,
		CaseInsensitive: in.CaseInsensitive,
	})
	if err != nil {
		return nil, noteListOutput{}, err
	}
	if notes == nil {
		notes = []note{}
	}
	return nil, noteListOutput{Notes: notes}, nil
}
