// Package memkind is what the `kind` of a remember call means: a plain
// memory, a summary, an update or a duplicate. The MCP tool, the HTTP route
// and the command line all call it, so the rules are written once. It uses
// only the public cheesedb API, so the library itself has no extra call
// for it.
package memkind

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/govinargo-labs/cheesedb"
)

// Kind says what a new memory is. It is the `kind` field of remember
// in MCP, HTTP and the command line, and it lives only in the API: on disk
// a summary is the role byte of its MEMORY record, and update and duplicate
// are a normal MEMORY plus an Outdated RECALL record for each older memory.
// A new kind later is one more value here, not a new field.
type Kind string

const (
	// Memory is a plain new fact. It is the default.
	Memory Kind = "memory"
	// Summary stands on all its sources (one leg): recalling any of them
	// removes it, and Rewritable says what is left to write a new one from.
	Summary Kind = "summary"
	// Update says the memory is newer than the ones it replaces: they are
	// hidden (Outdated), kept, and shown again if this memory is recalled.
	// It stands on its own legs only.
	Update Kind = "update"
	// Duplicate says the memory repeats the ones it replaces, from a new
	// source. It is stored like an Update: it stands on its own legs only,
	// and the older memories are shown again if it is recalled.
	Duplicate Kind = "duplicate"
)

// MaxReplaces is how many older memories one call may replace. Each one is
// a record written and synced under the agent's write lock (about 5 ms), so
// the cap keeps a call to about half a second.
const MaxReplaces = 100

// ErrNotReplaced means the new memory was saved, but another call changed
// an older one first, so that one could not be hidden. Do not repeat the
// call: the memory is already stored.
var ErrNotReplaced = errors.New("not replaced")

// Parse reads a kind. "" means Memory. An unknown kind is an
// cheesedb.ErrBadArgument error that names the choices.
func Parse(s string) (Kind, error) {
	switch k := Kind(s); k {
	case "":
		return Memory, nil
	case Memory, Summary, Update, Duplicate:
		return k, nil
	}
	return "", fmt.Errorf("%w: kind %q is not one of memory, summary, update, duplicate (memory is the default)", cheesedb.ErrBadArgument, s)
}

// Check checks, without opening anything, that kind, legs and
// replaces fit together. Each message says what is wrong and shows the
// right form. Do calls it; the MCP tool and the HTTP route call it
// first so a mistake is refused before any embedding model is used.
func Check(k Kind, legs []cheesedb.Leg, replaces []cheesedb.ID) error {
	if len(replaces) > MaxReplaces {
		return fmt.Errorf("%w: replaces lists %d memories, at most %d in one call, e.g. [56,57]; replace the rest in a second call",
			cheesedb.ErrBadArgument, len(replaces), MaxReplaces)
	}
	for i, id := range replaces {
		if id == 0 || slices.Contains(replaces[:i], id) {
			return fmt.Errorf("%w: replaces lists the ids of older memories, each once, e.g. [56]", cheesedb.ErrBadArgument)
		}
	}
	switch k {
	case Memory, Summary:
		if len(replaces) > 0 {
			return fmt.Errorf("%w: replaces only goes with kind update or duplicate, not kind %s; "+
				"to hide an older memory, use kind update (it changed) or kind duplicate (same fact, new source)", cheesedb.ErrBadArgument, k)
		}
		if k == Summary && len(legs) != 1 {
			return fmt.Errorf("%w: a summary takes all its sources as one leg, e.g. [[3,4,5]]", cheesedb.ErrBadArgument)
		}
	case Update, Duplicate:
		if len(replaces) == 0 {
			return fmt.Errorf("%w: kind %s needs replaces, the ids of the older memories, e.g. replaces [56]", cheesedb.ErrBadArgument, k)
		}
	default:
		_, err := Parse(string(k))
		return err
	}
	return nil
}

// checkScope refuses, before anything is written, a replacement the hide
// step would refuse: the new memory is written in scope mine, so old must be
// in mine or below it, with no tenant or shared scope in between.
func checkScope(mine, theirs string, old cheesedb.ID, scopes []cheesedb.ScopeInfo) error {
	if !within(theirs, mine) {
		return fmt.Errorf("%w: replaces %d, which is in scope %q; a memory in scope %q can only replace memories in that scope or below it",
			cheesedb.ErrScopeLink, old, theirs, mine)
	}
	for _, sc := range scopes {
		if sc.Kind != cheesedb.ScopePlain && sc.Path != mine && within(sc.Path, mine) && within(theirs, sc.Path) {
			return fmt.Errorf("%w: replaces %d, which is in scope %q; write the new memory in that scope to replace it",
				cheesedb.ErrScopeLink, old, sc.Path)
		}
	}
	return nil
}

// within reports whether scope path is scope or below it ("" is the root).
func within(path, scope string) bool {
	return scope == "" || path == scope || strings.HasPrefix(path, scope+"/")
}

// Do stores a memory of kind k, learned through legs. For Update
// and Duplicate, replaces names the older memories it hides: each must be
// a live memory this handle can see, not already outdated. Everything is
// checked before anything is written, so a typo leaves no new memory next
// to the old one it was meant to hide. The checks and the writes are not
// under one lock: of two calls replacing the same memory at once, one can
// save its memory and then fail to hide the old one.
//
// If the memory is saved but hiding an older one fails, it returns the new
// id with the error, so the caller can say which memory was saved.
func Do(a *cheesedb.Agent, k Kind, data []byte, legs []cheesedb.Leg, replaces []cheesedb.ID) (cheesedb.ID, error) {
	if err := Check(k, legs, replaces); err != nil {
		return 0, err
	}
	var scopes []cheesedb.ScopeInfo
	if len(replaces) > 0 {
		var err error
		if scopes, err = a.Scopes(); err != nil {
			return 0, err
		}
	}
	for _, old := range replaces {
		it, err := a.Get(old)
		switch {
		case err != nil:
			return 0, err
		case it.Kind != cheesedb.KindMemory:
			return 0, fmt.Errorf("%w: replaces %d, which is a lot; replaces takes memories (to remove a wrong source, recall it)", cheesedb.ErrBadArgument, old)
		case !it.Alive:
			return 0, fmt.Errorf("%w: replaces %d, which is recalled or expired", cheesedb.ErrBadArgument, old)
		case it.OutdatedRecord != 0:
			return 0, fmt.Errorf("%w: replaces %d, which is already outdated; replace the memory that replaced it instead", cheesedb.ErrBadArgument, old)
		}
		if err := checkScope(a.ScopePath(), it.Scope, old, scopes); err != nil {
			return 0, err
		}
	}
	var id cheesedb.ID
	var err error
	switch k {
	case Summary:
		id, err = a.Summarize(data, legs[0]...)
	default:
		id, err = a.Remember(data, legs...)
	}
	if err != nil {
		return 0, err
	}
	// After the memory, so each Outdated record names it.
	for _, old := range replaces {
		if _, err := a.RecallWith(old, cheesedb.Fair, cheesedb.Outdated, cheesedb.RecallOptions{Cause: id}); err != nil {
			if errors.Is(err, cheesedb.ErrBadArgument) {
				// It was fine when checked above: another call was faster.
				return id, fmt.Errorf("%w: memory %d is saved, but another call changed memory %d first, so it was not hidden by this one; do not send it again", ErrNotReplaced, id, old)
			}
			return id, fmt.Errorf("memory %d saved, but %d could not be replaced: %w", id, old, err)
		}
	}
	return id, nil
}
