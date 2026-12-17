package cmd

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/fleet"
)

// Page is the part every MCP tool result shares: one page of items, the
// contexts that failed, and how to fetch the rest.
//
// Errors lists every failed context on every page; a call that reached
// some contexts and not others is a partial result, never a tool error.
type Page[T any] struct {
	Items []T `json:"items"`
	// Total is how many items the whole result holds, across all pages.
	Total int `json:"total"`
	// Truncated is true when items stop short of the end: call the tool
	// again with the same arguments and cursor set to NextCursor.
	Truncated  bool           `json:"truncated"`
	NextCursor string         `json:"nextCursor,omitempty"`
	Errors     []ContextError `json:"errors"`
	// Warnings notes data that is present but incomplete (a list cut at its
	// limit, a list the server forbade).
	Warnings []string `json:"warnings,omitempty"`
}

// ContextError is one context that could not be queried. Cause is a short
// class ("connection refused", "timed out", "forbidden", ...); Error is the
// error text, cut to maxErrorLen.
type ContextError struct {
	Context string `json:"context"`
	Cause   string `json:"cause"`
	Error   string `json:"error"`
}

// maxErrorLen bounds one context's error text in a result.
const maxErrorLen = 300

func contextErrors(failures []fleet.Failure) []ContextError {
	out := make([]ContextError, 0, len(failures))
	for _, f := range failures {
		msg := f.Err.Error()
		if len(msg) > maxErrorLen {
			msg = msg[:maxErrorLen] + "..."
		}
		out = append(out, ContextError{Context: f.Context, Cause: fleet.Cause(f.Err), Error: msg})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Context < out[j].Context })
	return out
}

// cursor is where the next page starts, tied to the arguments that made
// it: a cursor from one query is refused by another.
type cursor struct {
	Offset int    `json:"o"`
	Key    string `json:"k"`
}

// maxOffset bounds a decoded cursor; no fleet result holds more items.
const maxOffset = 10_000_000

var errBadCursor = errors.New("invalid cursor: pass nextCursor from the previous result unchanged, with the same arguments")

// argsKey identifies one tool's query: the tool name and its arguments
// without the cursor.
func argsKey(tool string, args any) string {
	b, _ := json.Marshal(args)
	h := fnv.New64a()
	_, _ = h.Write([]byte(tool))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(b)
	return strconv.FormatUint(h.Sum64(), 36)
}

func encodeCursor(c cursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeCursor returns the offset s points at for the query key; an empty
// s is the first page.
func decodeCursor(s, key string) (int, error) {
	if s == "" {
		return 0, nil
	}
	if len(s) > 256 {
		return 0, errBadCursor
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, errBadCursor
	}
	var c cursor
	if err := json.Unmarshal(b, &c); err != nil || c.Offset < 0 || c.Offset > maxOffset {
		return 0, errBadCursor
	}
	if c.Key != key {
		return 0, fmt.Errorf("cursor belongs to another query: %w", errBadCursor)
	}
	return c.Offset, nil
}

// omittedNote is the marker an item carries when it was cut down because it
// alone was over the result size cap.
func omittedNote(what string, size, maxBytes int) string {
	return fmt.Sprintf("%s is %d bytes, over the %d byte result cap; read it with kubectl, or narrow the query", what, size, maxBytes)
}

// paginate fills page with as many items from offset as fit in maxBytes,
// measured as the JSON of whole (the tool's full result, which holds
// page). At least one item is always returned, so paging makes progress;
// shrink, when set, gets the chance to cut that item down first.
func paginate[T any](page *Page[T], whole any, items []T, offset, maxBytes int, key string, shrink func(T) T) error {
	offset = min(offset, len(items))
	page.Total = len(items)
	// Measure the result without items but with the longest cursor it
	// could carry, so the final page cannot outgrow the estimate.
	page.Items = []T{}
	page.Truncated = true
	page.NextCursor = encodeCursor(cursor{Offset: maxOffset, Key: key})
	base, err := json.Marshal(whole)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	budget := maxBytes - len(base)

	used := 0
	for i := offset; i < len(items); i++ {
		b, err := json.Marshal(items[i])
		if err != nil {
			return fmt.Errorf("encode item: %w", err)
		}
		size := len(b) + 1 // and its comma
		if used+size > budget {
			if i > offset {
				break
			}
			if shrink != nil {
				items[i] = shrink(items[i])
			}
		}
		page.Items = append(page.Items, items[i])
		used += size
	}
	end := offset + len(page.Items)
	page.Truncated = end < len(items)
	page.NextCursor = ""
	if page.Truncated {
		page.NextCursor = encodeCursor(cursor{Offset: end, Key: key})
	}
	return nil
}
