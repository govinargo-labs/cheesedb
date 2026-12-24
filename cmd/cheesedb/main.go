// Command cheesedb lets you try every cheesedb feature from the command line,
// including with a real LLM. Install it once, then run it from any folder:
//
//	go install ./cmd/cheesedb        (puts cheesedb in ~/go/bin; add that to your PATH)
//	cheesedb help
//
// It keeps everything in one home folder, ~/.cheesedb (or $CHEESEDB_DIR):
// the store in data/, each agent's token in tokens/, the demo in demo/. It
// never creates or deletes anything in the folder you run it from. Saving
// tokens in files is fine for trying things out; a real program must keep
// tokens secret, like passwords.
//
// # The API (package github.com/govinargo-labs/cheesedb)
//
// The store: one folder holding many agents.
//
//	cheesedb.Open(dir string) (*Store, error)
//	    Opens or creates the store folder (0700). Call once at startup.
//	(*Store).CreateAgent(name string) (Token, error)
//	    Creates an agent; returns its token ONCE (only a hash is kept).
//	    Names: 1-127 bytes, compared byte by byte. ErrAgentExists, ErrBadName.
//	(*Store).OpenAgent(tok Token) (*Agent, error)
//	    The only way to reach an agent. Opening twice shares one ledger.
//	    ErrBadToken for an unknown token.
//	(*Store).DeleteAgent(tok Token) error
//	    Removes the agent and its files. ErrAgentInUse while it is open.
//	(*Store).Close() error
//	    Closes every open agent; handles still held then return ErrClosed.
//
// Tokens: keep them safe, like passwords.
//
//	tok.String() string                 64 hex characters, to save somewhere
//	cheesedb.ParseToken(s string) (Token, error)
//
// An agent handle. No method takes an agent name or id: it can only reach
// its own agent.
//
//	(*Agent).AddLot(sourceType string, data []byte) (ID, error)
//	    Registers a source (sourceType: your label, 1-255 bytes).
//	(*Agent).Remember(data []byte, legs ...Leg) (ID, error)
//	    Stores a memory. Each Leg is a list of parent ids (lots or memories)
//	    that are ALL needed; several legs are alternatives.
//	    Refused: no legs, an empty leg, a repeated parent, identical legs
//	    (ErrBadLegs), an unknown parent (ErrUnknownID), a recalled parent
//	    (ErrDeadParent).
//	(*Agent).Recall(id ID, mode Mode, reason Reason) ([]ID, error)
//	    Recalls a lot or memory; returns the memories that died.
//	    mode: cheesedb.Fair (dies when no leg is left) or cheesedb.Strict (everything below dies)
//	    reason: cheesedb.Untrusted (text stays on disk until Compact)
//	            cheesedb.Erase (text of it and of everything dead below it is
//	            erased from disk before Recall returns)
//	(*Agent).Compact() (int, error)
//	    Erases the text of every dead record (e.g. Untrusted recalls).
//	(*Agent).Active() ([]ID, error)
//	    The ids of every live memory.
//	(*Agent).Get(id ID) (Item, error)
//	    One lot or memory: Item{ID, Kind (cheesedb.KindLot / cheesedb.KindMemory),
//	    Data, Alive, Redacted}. Data is nil once Redacted.
//	(*Agent).Trace(id ID) (Trace, error)
//	    Where a lot or memory comes from: it and everything it was built on,
//	    each once, in id order. Trace{Root, Nodes []TraceNode}; a TraceNode
//	    is an Item plus SourceType (lots) and Legs (memories).
//	(*Agent).Verify() ([32]byte, error)
//	    Re-checks the whole log on disk; returns the head fingerprint.
//	    Keep a copy elsewhere to detect a rebuilt or shortened log later.
//	(*Agent).Report() Report
//	    What opening found: Records, DroppedBytes, ResumedRollover, FinishedErase,
//	    UnfinishedErase and EraseErr (an erase a broken vector index holds up).
//	(*Agent).Close() error
//
// Errors to check with errors.Is: ErrBadName, ErrAgentExists, ErrBadToken,
// ErrAgentInUse, ErrClosed, ErrUnknownID, ErrDeadParent, ErrBadLegs,
// ErrBadArgument, ErrCorrupt.
package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/govinargo-labs/cheesedb"
	"github.com/govinargo-labs/cheesedb/internal/private"
	"github.com/govinargo-labs/cheesedb/internal/tools"
)

// The home folder and the folders inside it, set by setDirs at startup.
var homeDir, dataDir, tokenDir, demoDir string

// makeHome creates the home folder (0700). cheesedb.Open creates only its own
// folder, not the ones above it, so the first `agent create` or `demo` needs
// this.
func makeHome() error {
	return private.MkdirAll(homeDir)
}

const usage = `cheesedb: try cheesedb from the command line.
Everything is kept in ~/.cheesedb (change it with CHEESEDB_DIR=/some/folder).

Agents
  cheesedb agent create <agent>               create an agent (token saved in tokens/)
  cheesedb agent delete <agent>               delete an agent and all its files

Sources and memories
  cheesedb lot <agent> <sourceType> "<text>"  add a source, prints its id
  cheesedb remember <agent> "<text>" <legs>  add a memory; each leg is ids joined
                                              by commas: "1 2" = from 1 OR 2,
                                              "4,5" = needs 4 AND 5
  cheesedb remember --kind summary <agent> "<text>" <ids>
                                              add a summary of ids joined by commas,
                                              e.g. 3,4,5; if one is recalled, recall
                                              lists the rest to write a new summary from
  cheesedb remember --kind update --replaces <ids> <agent> "<text>" <legs>
                                              the new memory is newer than older ones (ids
                                              joined by commas): they leave active and search
                                              but are kept; recall the record get shows to undo
  cheesedb remember --kind duplicate --replaces <ids> <agent> "<text>" <legs>
                                              the same fact from a new source: the older ones
                                              are hidden too, and the new memory also stays
                                              alive as long as they are

Looking
  cheesedb show <agent>                       every lot and memory: alive? erased? text
  cheesedb active <agent>                     live memories only
  cheesedb get <agent> <id>                   one record
  cheesedb trace <agent> <id>                 where a record comes from: its legs,
                                              down to the sources
  cheesedb find <agent> "<text>"              search the raw files on disk for text

Search by meaning (needs an embedding model in <home>/llm.conf; see embed.go)
  cheesedb search <agent> "<question>" [k]    the k memories closest in meaning (default 10)
                                              that stand out from the rest; --all shows
                                              them even when none does (search_margin)
  cheesedb embed <agent>                      make every live memory searchable (again);
                                              after that, remember does it for each new one
  cheesedb index <agent> [drop <name>]        list the agent's indexes, or drop one

Removing
  cheesedb recall <agent> <id> fair|strict retract|retract_and_erase [because <id>]
                                              retract keeps the text on disk until compact;
                                              "because 12": lot or memory 12 (a correction,
                                              say) is why; kept with the recall for good
  cheesedb forget <agent> "<what>"            find the memory closest in meaning, show what
                                              would go with it, erase after a yes
                                              (needs the embedding model)
  cheesedb compact <agent>                    erase the text of every dead record

Scopes (parts of one agent, e.g. one per customer)
  cheesedb scope <agent> <path> plain|tenant|shared
                                              create a scope; a tenant's items can only be
                                              used inside it, a shared one's by anyone
  cheesedb scopes <agent>                     list the scopes, their kind and live items
  cheesedb erase-scope <agent> <path>         erase a scope and everything in it, for good
                                              (its text, vectors and names leave the disk)
  cheesedb --scope <path> [--cite <path>]... <command> <agent> ...
                                              any command, limited to that scope: writes go
                                              there, and it sees only that scope, the scopes
                                              below it and the cited ones (read only);
                                              also for mcp: cheesedb --scope acme mcp bot

Filters (active, search and ask)
  --since 7d | 2025-06-01                     only what was written since then
  --until 7d | 2025-06-01                     only what was written before then
  --type email                                only sources of that type, and what was
                                              learned from them
  --from <id>                                 only that lot or memory and what was learned
                                              from it

Expiry
  cheesedb <command> <agent> --ttl 30d ...    what the command writes is forgotten after
                                              30 days (d, h, m or s): hidden at once, made
                                              permanent by the next command or by expire;
                                              the text stays on disk until compact
  cheesedb expire <agent>                     record every expiry that has passed

Checking
  cheesedb verify <agent>                     check the whole log, print the head fingerprint
  cheesedb version                            print the version of this command

With an LLM (any OpenAI-compatible server, set in <home>/llm.conf; see llm.go)
  cheesedb learn <agent>                      the LLM turns live sources into memories
  cheesedb ask <agent> "<question>" [k]       search finds the k closest live memories
                                              (default 10), the LLM answers from them only;
                                              needs the embedding model too
  cheesedb demo                               the full story, compared with a naive store

For AI apps (MCP)
  cheesedb mcp <agent>                        serve the agent's memory as tools; the app
                                              starts it, e.g.
                                              claude mcp add cheesedb -- cheesedb mcp alice

As a server (HTTP + JSON, for any language; details: cheesedb serve --help)
  cheesedb serve                              serve <home>/data on 127.0.0.1:7700
`

func main() {
	if err := setDirs(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// setDirs picks the home folder: $CHEESEDB_DIR, or ~/.cheesedb. One fixed
// folder means cheesedb reaches the same agents from wherever it runs, and the
// demo's delete-and-recreate only ever touches <home>/demo, never the folder
// you are standing in.
func setDirs() error {
	root := os.Getenv("CHEESEDB_DIR")
	if root == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		root = filepath.Join(h, ".cheesedb")
	}
	homeDir = root
	dataDir = filepath.Join(root, "data")
	tokenDir = filepath.Join(root, "tokens")
	demoDir = filepath.Join(root, "demo")
	return nil
}

// scopeFlag and citeFlags come from --scope and --cite. When set, every
// command works on a handle limited to that scope (Agent.Scope), MCP
// included: the model then sees only that part of the agent.
var (
	scopeFlag string
	citeFlags []string
	ttlFlag   string // --ttl: what the command writes expires after this long

	// filterFlags holds --since, --until, --type and --from, by the name
	// of the MCP argument each one fills (since, until, source_type,
	// from). Only active, search and ask take them.
	filterFlags map[string]string
)

// filterFlagNames maps each filter flag to its MCP argument name.
var filterFlagNames = map[string]string{"--since": "since", "--until": "until", "--type": "source_type", "--from": "from"}

// filterArgs returns the filter flags as tool arguments (from as a number).
func filterArgs() (map[string]any, error) {
	out := map[string]any{}
	for k, v := range filterFlags {
		out[k] = v
		if k == "from" {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil || n == 0 {
				return nil, fmt.Errorf("--from needs an id, got %q", v)
			}
			out[k] = n
		}
	}
	return out, nil
}

// filter returns the filter flags as a cheesedb.Filter.
func filter() (cheesedb.Filter, error) {
	var f cheesedb.Filter
	args, err := filterArgs()
	if err != nil {
		return f, err
	}
	now := time.Now()
	if v, ok := args["since"].(string); ok {
		if f.Since, err = cheesedb.ParseWhen(v, now); err != nil {
			return f, err
		}
	}
	if v, ok := args["until"].(string); ok {
		if f.Until, err = cheesedb.ParseWhen(v, now); err != nil {
			return f, err
		}
	}
	f.SourceType = filterFlags["source_type"]
	if n, ok := args["from"].(uint64); ok {
		f.From = cheesedb.ID(n)
	}
	return f, nil
}

// takeScopeFlags removes "--scope <path>" and "--cite <path>" (each also
// as --flag=path; --cite may repeat) from args, wherever they are, and
// sets scopeFlag and citeFlags.
func takeScopeFlags(args []string) ([]string, error) {
	scopeFlag, citeFlags, ttlFlag, filterFlags = "", nil, "", map[string]string{}
	var rest []string
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		_, isFilter := filterFlagNames[name]
		if name != "--scope" && name != "--cite" && name != "--ttl" && !isFilter {
			rest = append(rest, args[i])
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("%s needs a value; see: cheesedb help", name)
			}
			i++
			val = args[i]
		}
		switch name {
		case "--scope":
			scopeFlag = val
		case "--ttl":
			ttlFlag = val
		case "--cite":
			citeFlags = append(citeFlags, val)
		default:
			filterFlags[filterFlagNames[name]] = val
		}
	}
	return rest, nil
}

func run(args []string) error {
	args, err := takeScopeFlags(args)
	if err != nil {
		return err
	}
	scoped := scopeFlag != "" || len(citeFlags) > 0 || ttlFlag != ""
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" {
		fmt.Print(usage)
		return nil
	}
	cmd, args := args[0], args[1:]
	if scoped && (cmd == "serve" || cmd == "demo" || cmd == "agent") {
		return fmt.Errorf("%s does not take --scope, --cite or --ttl", cmd)
	}
	if len(filterFlags) > 0 && cmd != "active" && cmd != "search" && cmd != "ask" {
		return fmt.Errorf("%s does not take --since, --until, --type or --from (active, search and ask do)", cmd)
	}
	cutWarned = false
	need := func(n int) error {
		if len(args) < n {
			return fmt.Errorf("%s needs %d argument(s); see: cheesedb help", cmd, n)
		}
		return nil
	}

	switch cmd {
	case "version":
		fmt.Println("cheesedb", version())
		return nil
	case "demo":
		return demo()
	case "serve":
		return serveCommand(args)
	case "mcp":
		if len(args) < 1 {
			return errors.New("use: cheesedb mcp <agent>  (started by an MCP app, not by hand)")
		}
		return mcpCommand(args[0])
	case "remember":
		return rememberCommand(args)
	case "search":
		return searchCommand(args)
	case "ask":
		return askCommand(args)
	case "learn":
		return learnCommand(args)
	case "forget":
		return forgetCommand(args)
	case "embed":
		return embedCommand(args)
	case "index":
		return indexCommand(args)
	case "agent":
		if len(args) < 2 || (args[0] != "create" && args[0] != "delete") {
			return errors.New("use: cheesedb agent create <agent>  or  cheesedb agent delete <agent>")
		}
		if args[0] == "create" {
			return create(dataDir, args[1])
		}
		return deleteAgent(args[1])
	}

	if err := need(1); err != nil {
		return err
	}
	s, a, err := openNoted(os.Stdout, args[0])
	if err != nil {
		return err
	}
	defer s.Close()
	defer a.Close()
	rep := a.Report()
	name, args := args[0], args[1:]

	switch cmd {
	case "lot":
		if len(args) < 2 {
			return errors.New(`lot needs <agent> <sourceType> "<text>"`)
		}
		id, err := a.AddLot(args[0], []byte(args[1]))
		if err == nil {
			fmt.Println("lot", id)
		}
		return err
	case "show":
		return show(a)
	case "active":
		return active(a)
	case "get":
		if len(args) < 1 {
			return errors.New("get needs <agent> <id>")
		}
		id, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return err
		}
		it, err := a.Get(cheesedb.ID(id))
		if err == nil {
			printItem(it)
		}
		return err
	case "trace":
		if len(args) < 1 {
			return errors.New("trace needs <agent> <id>")
		}
		id, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return err
		}
		t, err := a.Trace(cheesedb.ID(id))
		if err == nil {
			fmt.Println(tools.TraceText(t, true))
		}
		return err
	case "find":
		if len(args) < 1 {
			return errors.New(`find needs <agent> "<text>"`)
		}
		if scoped {
			return errors.New("find reads the raw files of the whole agent; it cannot be limited to a scope")
		}
		return find(dataDir, name, args[0])
	case "scope":
		if len(args) < 2 {
			return errors.New("scope needs <agent> <path> plain|tenant|shared")
		}
		kinds := map[string]cheesedb.ScopeKind{"plain": cheesedb.ScopePlain, "tenant": cheesedb.ScopeTenant, "shared": cheesedb.ScopeShared}
		k, ok := kinds[args[1]]
		if !ok {
			return fmt.Errorf("scope kind %q: use plain, tenant or shared", args[1])
		}
		if err := a.CreateScope(args[0], k); err != nil {
			return err
		}
		fmt.Printf("scope %q is %s\n", args[0], args[1])
		return nil
	case "scopes":
		scopes, err := a.Scopes()
		if err != nil {
			return err
		}
		if len(scopes) == 0 {
			fmt.Println("(no scopes)")
		}
		for _, sc := range scopes {
			kind := map[cheesedb.ScopeKind]string{cheesedb.ScopePlain: "plain", cheesedb.ScopeTenant: "tenant", cheesedb.ScopeShared: "shared"}[sc.Kind]
			fmt.Printf("%-40s %-7s %d live\n", sc.Path, kind, sc.Live)
		}
		return nil
	case "erase-scope":
		if len(args) < 1 {
			return errors.New("erase-scope needs <agent> <path>")
		}
		removed, err := a.EraseScope(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("erased scope %q: everything in it is dead and its text is gone; memories removed: %v\n", args[0], removed)
		return nil
	case "recall":
		var because string
		switch {
		case len(args) == 5 && args[3] == "because":
			because = args[4]
		case len(args) != 3:
			return errors.New("recall needs <agent> <id> fair|strict retract|retract_and_erase [because <id>]")
		}
		return recall(a, name, args[0], args[1], args[2], because)
	case "expire":
		n, err := a.Expire()
		if err == nil {
			fmt.Println("recorded", n, "expired item(s); their text stays until `compact`")
		}
		return err
	case "compact":
		n, err := a.Compact()
		if err == nil {
			fmt.Println("erased the text of", n, "dead record(s)")
		}
		return err
	case "verify":
		head, err := a.Verify()
		if err != nil {
			return err
		}
		if rep.Cuts != "" {
			// The chain of what is left checks out, but records were lost:
			// "OK" would hide that.
			fmt.Printf("head fingerprint: %x\n", head)
			return errors.New("NOT OK: the hash chain is intact, but the end of the log was cut off (see the warning above)")
		}
		fmt.Printf("OK. head fingerprint: %x\n", head)
		return nil
	}
	return fmt.Errorf("unknown command %q; see: cheesedb help", cmd)
}

// cutWarned keeps the cut warning to once per command: some commands open
// the agent several times (forget searches, previews, then erases).
var cutWarned bool

// openNoted opens agent name for a command and tells the person what the
// open found: what it repaired, and the cuts the log has had, on every
// command while any are listed. The MCP server uses openAgent, since its
// stdout carries only protocol messages.
func openNoted(w io.Writer, name string) (*cheesedb.Store, *cheesedb.Agent, error) {
	s, a, err := openAgent(dataDir, name)
	if err != nil {
		return nil, nil, err
	}
	rep := a.Report()
	if rep.Notable() {
		fmt.Fprintf(w, "note: opening found %+v\n", withoutCuts(rep))
	}
	if rep.ClockAhead > 0 {
		fmt.Fprintf(w, "note: the newest record was written %s ahead of this computer's clock; until the clock passes it, new records carry that time and expire waits\n",
			rep.ClockAhead.Round(time.Second))
	}
	if rep.Cuts != "" && !cutWarned {
		cutWarned = true
		fmt.Fprint(w, cutWarning(rep.Cuts))
	}
	return s, a, nil
}

// withoutCuts leaves the cuts out of a report, so the note about this open
// does not repeat the warning that lists them.
func withoutCuts(rep cheesedb.Report) cheesedb.Report {
	rep.Cuts = ""
	return rep
}

// cutWarning explains the tail cuts an agent's log has had. It is shown on
// every command, not only on the open that cut, because the cut records
// are gone for good.
func cutWarning(cuts string) string {
	return "warning: the end of this agent's log was cut off, so memories may be missing:\n  " +
		strings.ReplaceAll(cuts, "\n", "\n  ") + "\n" +
		"A crash can leave an unfinished write that has to be cut, and an edit to the file looks the same.\n" +
		"If you kept a head fingerprint from `cheesedb verify`, compare it with the one now.\n"
}

// tokenPath keeps each agent's token in a file named by the hex of its
// name, the same way the store names folders, so no name can escape.
func tokenPath(name string) string {
	return filepath.Join(tokenDir, hex.EncodeToString([]byte(name))+".token")
}

func create(dir, name string) error {
	if err := makeHome(); err != nil {
		return err
	}
	s, err := openStore(dir)
	if err != nil {
		return err
	}
	defer s.Close()
	tok, err := s.CreateAgent(name)
	if err != nil {
		return err
	}
	if err := private.MkdirAll(tokenDir); err != nil {
		return err
	}
	if err := private.WriteFile(tokenPath(name), []byte(tok.String())); err != nil {
		return err
	}
	fmt.Printf("created %q; token saved in %s\n", name, tokenPath(name))
	return nil
}

// openStore is cheesedb.Open with a hint when the store is locked: the
// likely reason is a cheesedb serve holding it.
func openStore(dir string) (*cheesedb.Store, error) {
	s, err := cheesedb.Open(dir)
	if errors.Is(err, cheesedb.ErrLocked) {
		return nil, fmt.Errorf("%w\n(is cheesedb serve running on this store? stop it, or send requests to it over HTTP)", err)
	}
	return s, err
}

func openAgent(dir, name string) (*cheesedb.Store, *cheesedb.Agent, error) {
	b, err := os.ReadFile(tokenPath(name))
	if err != nil {
		return nil, nil, fmt.Errorf("no token for %q (create it first: cheesedb agent create %s): %w", name, name, err)
	}
	tok, err := cheesedb.ParseToken(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, nil, err
	}
	s, err := openStore(dir)
	if err != nil {
		return nil, nil, err
	}
	a, err := s.OpenAgent(tok)
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	// Make expiries that have passed permanent before anything else, as
	// the server does every minute. Reads hide expired items anyway, so a
	// failure here (a clock set back) is only a note.
	if _, err := a.Expire(); err != nil {
		fmt.Fprintln(os.Stderr, "note: expired items not recorded yet:", err)
	}
	if scopeFlag != "" || len(citeFlags) > 0 {
		h, err := a.Scope(scopeFlag, citeFlags...)
		a.Close()
		if err != nil {
			s.Close()
			return nil, nil, err
		}
		a = h
	}
	if ttlFlag != "" {
		d, err := cheesedb.ParseTTL(ttlFlag)
		var h *cheesedb.Agent
		if err == nil {
			h, err = a.TTL(d)
		}
		a.Close()
		if err != nil {
			s.Close()
			return nil, nil, err
		}
		a = h
	}
	return s, a, nil
}

func deleteAgent(name string) error {
	b, err := os.ReadFile(tokenPath(name))
	if err != nil {
		return fmt.Errorf("no token for %q: %w", name, err)
	}
	tok, err := cheesedb.ParseToken(strings.TrimSpace(string(b)))
	if err != nil {
		return err
	}
	s, err := openStore(dataDir)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.DeleteAgent(tok); err != nil {
		return err
	}
	os.Remove(tokenPath(name))
	fmt.Printf("deleted %q\n", name)
	return nil
}

// parseLegs turns ["1", "2"] into two legs [1] [2], and ["4,5"] into one
// leg [4 5].
func parseLegs(args []string) ([]cheesedb.Leg, error) {
	var legs []cheesedb.Leg
	for _, a := range args {
		var leg cheesedb.Leg
		for _, part := range strings.Split(a, ",") {
			id, err := strconv.ParseUint(strings.TrimSpace(part), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("leg %q: ids must be numbers joined by commas", a)
			}
			leg = append(leg, cheesedb.ID(id))
		}
		legs = append(legs, leg)
	}
	return legs, nil
}

func printItem(it cheesedb.Item) {
	kind := "lot   "
	if it.Kind == cheesedb.KindMemory {
		kind = "memory"
		if it.Role == cheesedb.RoleSummary {
			kind = "summary"
		}
	}
	state := "alive"
	if !it.Alive {
		state = "DEAD "
	}
	if it.RecalledBecause != 0 {
		state = fmt.Sprintf("DEAD (because of %d)", it.RecalledBecause)
	}
	if it.OutdatedRecord != 0 {
		state = fmt.Sprintf("alive, outdated by record %d", it.OutdatedRecord)
		if it.OutdatedBy != 0 {
			state += fmt.Sprintf(", see %d", it.OutdatedBy)
		}
	}
	text := fmt.Sprintf("%q", it.Data)
	if it.Redacted {
		text = "(text erased from disk)"
	}
	where := ""
	if it.Scope != "" {
		where = " in " + it.Scope
	}
	from := ""
	if it.Kind == cheesedb.KindMemory {
		from = " from " + legsText(it.Legs)
	} else if it.SourceType != "" {
		from = " (" + it.SourceType + ")"
	}
	fmt.Printf("[%d] %s %s%s %s%s\n", it.ID, kind, state, where, text, from)
}

// legsText writes legs as the remember command takes them: "1 2,3" is
// learned from 1, or from 2 and 3 together.
func legsText(legs []cheesedb.Leg) string {
	parts := make([]string, len(legs))
	for i, leg := range legs {
		ids := make([]string, len(leg))
		for j, p := range leg {
			ids[j] = strconv.FormatUint(uint64(p), 10)
		}
		parts[i] = strings.Join(ids, ",")
	}
	return strings.Join(parts, " ")
}

// show lists every lot and memory. The handle has no "count" method, but
// this process just opened the agent, so Report().Records is the number of
// records on disk; ids 1..Records cover them (RECALL records are skipped).
func show(a *cheesedb.Agent) error {
	for id := cheesedb.ID(1); id <= cheesedb.ID(a.Report().Records); id++ {
		it, err := a.Get(id)
		if errors.Is(err, cheesedb.ErrUnknownID) {
			continue // a RECALL record
		}
		if err != nil {
			return err
		}
		printItem(it)
	}
	return nil
}

func active(a *cheesedb.Agent) error {
	f, err := filter()
	if err != nil {
		return err
	}
	ids, err := a.ActiveWhere(f)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		fmt.Println("(no live memories)")
	}
	for _, id := range ids {
		it, err := a.Get(id)
		if err != nil {
			return err
		}
		printItem(it)
	}
	return nil
}

func recall(a *cheesedb.Agent, name, idArg, modeArg, reasonArg, becauseArg string) error {
	id, err := strconv.ParseUint(idArg, 10, 64)
	if err != nil {
		return err
	}
	var cause uint64
	if becauseArg != "" {
		if cause, err = strconv.ParseUint(becauseArg, 10, 64); err != nil {
			return fmt.Errorf("because needs an id: %w", err)
		}
	}
	mode := map[string]cheesedb.Mode{"fair": cheesedb.Fair, "strict": cheesedb.Strict}[modeArg]
	reason := map[string]cheesedb.Reason{"retract": cheesedb.Untrusted, "retract_and_erase": cheesedb.Erase}[reasonArg]
	if mode == 0 || reason == 0 {
		return errors.New("recall needs fair|strict and retract|retract_and_erase")
	}
	res, err := a.RecallWith(cheesedb.ID(id), mode, reason, cheesedb.RecallOptions{Cause: cheesedb.ID(cause)})
	if err != nil {
		return err
	}
	removed := res.Removed
	if reason == cheesedb.Untrusted && len(removed) == 0 && res.Elsewhere == 0 {
		// Perhaps an outdated record, whose recall removes nothing: say what changed.
		if _, err := a.Get(cheesedb.ID(id)); errors.Is(err, cheesedb.ErrUnknownID) {
			fmt.Printf("recalled outdated record %d; the memory it hid shows again\n", id)
			return nil
		}
	}
	fmt.Printf("recalled %d; memories removed: %v\n", id, removed)
	if res.Elsewhere > 0 {
		fmt.Printf("also removed %d outside this scope\n", res.Elsewhere)
	}
	rw, err := a.Rewritable(cheesedb.ID(id), removed)
	if err != nil {
		return err
	}
	// cheesedb does not write the new summary (it calls no model for
	// this); it says what is left and how to store one.
	where := ""
	if scopeFlag != "" {
		where = " --scope " + scopeFlag
	}
	for _, r := range rw {
		ids := make([]string, len(r.Sources))
		for i, s := range r.Sources {
			ids[i] = fmt.Sprint(s)
		}
		fmt.Printf("summary %d lost a source; %d left: %v. To replace it, write a new summary of them:\n"+
			"  cheesedb%s remember --kind summary %s \"<new summary>\" %s\n", r.Summary, len(r.Sources), r.Sources, where, name, strings.Join(ids, ","))
	}
	if reason == cheesedb.Untrusted {
		fmt.Println("(retract: their text is still on disk until `compact`; try `find`)")
	}
	return nil
}

func find(dir, name, text string) error {
	hits, err := findHits(dir, name, text)
	if err != nil {
		return err
	}
	for _, h := range hits {
		fmt.Printf("  found in %s at byte %d: …%s…\n", h.file, h.at, h.context)
	}
	if len(hits) == 0 {
		fmt.Printf("  %q: not found anywhere in %s (searched every file, byte by byte)\n",
			text, filepath.Join(dir, hex.EncodeToString([]byte(name))))
	}
	return nil
}

// hit is one place where findHits found the text.
type hit struct {
	file    string
	at      int    // byte offset in the file
	context string // the bytes around it, unprintable ones shown as '.'
}

// findHits searches every file of an agent, byte by byte and ignoring case,
// for text: the honest test of whether something is still on disk. It reads
// the files directly, not through cheesedb, including those in the agent's
// vector index folders.
func findHits(dir, name, text string) ([]hit, error) {
	folder := filepath.Join(dir, hex.EncodeToString([]byte(name)))
	needle := asciiLower([]byte(text))
	var hits []hit
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(folder, path)
		lower := asciiLower(b)
		for i := 0; ; {
			j := bytes.Index(lower[i:], needle)
			if j < 0 {
				break
			}
			at := i + j
			from, to := max(0, at-25), min(len(b), at+len(needle)+25)
			hits = append(hits, hit{rel, at, printable(b[from:to])})
			i = at + len(needle)
		}
		return nil
	})
	return hits, err
}

// asciiLower lower-cases A-Z only and keeps every other byte, so positions
// in the result match positions in the file. (bytes.ToLower treats input as
// UTF-8 text; on binary data it can change the length and shift positions.)
func asciiLower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

func printable(b []byte) string {
	out := make([]byte, len(b))
	for i, c := range b {
		if c < 32 || c > 126 {
			c = '.'
		}
		out[i] = c
	}
	return string(out)
}
