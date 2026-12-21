// Package memkind is what the `kind` of a remember call means: a plain
// memory, a summary, an update or a duplicate. The MCP tool, the HTTP route
// and the command line all call it, so the rules are written once. It uses
// only the public cheesedb API, so the library itself has no extra call
// for it.
package memkind

import (
	"fmt"
	"slices"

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
	// source. They are hidden like an update, and the memory also stands on
	// each of them (one extra leg per older memory), so the fact lives while
	// the new source or any of the old memories is alive.
	Duplicate Kind = "duplicate"
)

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

// Do stores a memory of kind k, learned through legs. For Update
// and Duplicate, replaces names the older memories it hides: each must be
// a live memory this handle can see, not already outdated. Everything is
// checked before anything is written, so a typo leaves no new memory next
// to the old one it was meant to hide.
//
// If the memory is saved but hiding an older one fails, it returns the new
// id with the error, so the caller can say which memory was saved.
func Do(a *cheesedb.Agent, k Kind, data []byte, legs []cheesedb.Leg, replaces []cheesedb.ID) (cheesedb.ID, error) {
	if err := Check(k, legs, replaces); err != nil {
		return 0, err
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
	}
	var id cheesedb.ID
	var err error
	switch k {
	case Summary:
		id, err = a.Summarize(data, legs[0]...)
	case Duplicate:
		// One extra leg [old] per older memory, unless the caller gave it.
		legs = slices.Clone(legs)
		for _, old := range replaces {
			if !slices.ContainsFunc(legs, func(l cheesedb.Leg) bool { return slices.Equal(l, cheesedb.Leg{old}) }) {
				legs = append(legs, cheesedb.Leg{old})
			}
		}
		id, err = a.Remember(data, legs...)
	default:
		id, err = a.Remember(data, legs...)
	}
	if err != nil {
		return 0, err
	}
	// After the memory, so each Outdated record names it.
	for _, old := range replaces {
		if _, err := a.RecallWith(old, cheesedb.Fair, cheesedb.Outdated, cheesedb.RecallOptions{Cause: id}); err != nil {
			return id, fmt.Errorf("memory %d saved, but %d could not be replaced: %w", id, old, err)
		}
	}
	return id, nil
}
