# cheesedb architecture

How the engine is built, as it stands now.

![cheesedb internals: in-memory state rebuilt on open from a snapshot and
the log, append-only segments on disk, and the three-part record](docs/architecture.png)

The picture must match this file. When a design change affects anything shown in it, the picture gets updated too: edit its source, [docs/diagram/architecture.html](docs/diagram/architecture.html), and render it with the command at the top of that file.

The `cheesedb` command (`cmd/cheesedb/`) is a command-line tool and LLM demo for trying everything.

## 1. The model in one paragraph

An agent stores **memories**. Each memory records the **legs** it was learned from. A leg is a list of parents (sources called **lots**, or other memories), and it holds only while ALL of its parents are alive. A memory lives while ANY leg holds (Fair recall), or dies if a recalled node appears anywhere in its ancestry (Strict recall). Recalling a source therefore removes exactly what depended on it.

The caller reaches an agent's data only through a handle opened with a token:

```
cheesedb.Open(dir) -> *Store             the folder holding all agents
  CreateAgent(name) -> Token          returns the token once; the store keeps only its SHA-256
  OpenAgent(token)  -> *Agent         the only way to reach an agent
  DeleteAgent(token)                  removes the agent's folder; refused while it is open

*Agent (no method takes an agent name or id):
  AddLot      register a source
  Remember    store a memory with its legs
  Recall      recall a lot or memory, Fair or Strict
  RecallWith  Recall with options: the cause to keep, the removal a preview showed
  Active      the memories currently alive
  Get         one lot or memory: kind, data, alive
  Trace       a lot or memory and everything it was built on, down to the lots
  Verify      check the log on disk; returns the head fingerprint
  Compact     erase the content of every dead record
  Close
```

Signatures (package `cheesedb`, wrapping `internal/ledger`):
- `AddLot(sourceType string, data []byte) (ID, error)`
- `Remember(data []byte, legs ...Leg) (ID, error)`
- `Recall(id ID, mode Mode, reason Reason) ([]ID, error)`: returns the memories it newly removed, in id order.
- `RecallWith(id ID, mode Mode, reason Reason, o RecallOptions) (RecallResult, error)`: `o.Cause` is the lot or memory that showed the item was wrong, kept in the RECALL record for good (section 10, "Recall cause"); `o.Expect` makes the recall happen only if it would remove exactly what a preview (`WouldRecallCount`) said, checked under the write lock, else `ErrChanged` and nothing written. A person or model who approved a preview therefore never loses more than they saw, even with other writers on the agent.
- `WouldRecall(id ID, mode Mode) ([]ID, error)`: what `Recall` would remove now, without writing anything (a preview, to ask a person before a permanent recall). It walks like `Recall` but keeps the deaths it imagines in maps on the side; a write in between can change the answer, so `Recall`'s own result is the one to trust.
- `Active() ([]ID, error)`
- `Get(id ID) (Item, error)`
- `Trace(id ID) (Trace, error)`: read only. `Trace{Root, Nodes}` lists the root and every ancestor once, in id order (parents first, root last); a `TraceNode` is the `Item` that `Get` returns for it (legs, source type, state, scope, recall cause). The ancestor ids come from the in-memory state, walked up the parent lists with a stack and a seen set, so a shared ancestor costs one visit; each node is then read like `Get`. A scoped handle's trace leaves out every node outside its view, and each node shows only visible parents, as `Get` does. Redaction keeps the structural section, so an erased record still appears with its legs and source type but no text. `internal/tools.TraceText` prints it as an indented tree for both the command and the MCP tool.
- `Verify() ([32]byte, error)`

The example in `README.md` runs as a test (`example_test.go`).

## 2. Packages

```
cheesedb/             module github.com/govinargo-labs/cheesedb
  go.mod
  *.go                public API, package cheesedb: a folder of agents, token-based
                      agent handles (cheesedb.go, lock_*.go)
  internal/record/    one record <-> bytes. No files; pure functions.
  internal/logfile/   the segments: Append + fsync, replay on Open (or from a saved position), torn-tail recovery.
  internal/ledger/    memory logic: lots, legs, recall. state.go is the pure in-memory graph.
                      vector.go: vector indexes (section 9).
  internal/vecindex/  the in-memory vectors of one index (one byte per value) and exact
                      search. No files, no locks: the ledger hands it a function that
                      reads a record's exact vector.
  internal/tools/     the model-facing tools (add_lot, remember, recall, get,
                      list_memories, trace, and search when the host has an embedding
                      model):
                      JSON schemas plus the code that runs one call. The host opens the
                      agent and supplies the model; the tools call the model before
                      opening the store, so a slow model never holds the lock. With a
                      model, remember also embeds into the index "default". No tool takes
                      an agent. Knows nothing about MCP.
  internal/server/    HTTP + JSON over one open store (preview): one request = one Agent
                      method; the Authorization token picks the agent, and no route or
                      body field names one. Error codes, body and request limits,
                      browser checks (Origin, Host). warm.go keeps recently used agents
                      open between requests (in RAM; idle and least-recently-used ones
                      close). Never calls a model: vectors arrive in the request.
                      Options.Guard (set by `serve --guard`, nil otherwise, in RAM)
                      checks new text before it is stored.
                      GET /v1/items/{id} withholds a recalled item's text (withheld:
                      true); POST /v1/recall takes "because" (the cause) and "expect"
                      (refused with 409 changed if the removal is no longer that).
                      Options.AgentRoutes lets the command add routes behind the same
                      checks (token, scope headers, limits, body size); that is how
                      /mcp is served, so this package knows nothing about MCP.
  internal/benchgen/  the shared benchmark workload
  bench/              separate module: SQLite, PostgreSQL and Neo4j comparison
  examples/vector-search/  a runnable demo of vector search and recall
                      (`go run ./examples/vector-search`)
  cmd/cheesedb/       the `cheesedb` command: tries every feature, plus an LLM demo
                      (`go install ./cmd/cheesedb`, then `cheesedb help`). Keeps its
                      data in ~/.cheesedb or $CHEESEDB_DIR. Not part of the library.
                      `cheesedb mcp <agent>` (mcp.go) serves internal/tools to an MCP
                      app over stdin/stdout, one JSON-RPC message per line, and opens
                      the store only for the length of each tool call. embed.go is the
                      embedding client (OpenAI-compatible /embeddings); search.go has
                      `search`, `ask` (search, then the chat model answers from those
                      memories only), `forget` (search, preview with WouldRecall,
                      erase after a yes), `embed` (rebuild the index) and `index`.
                      `cheesedb serve` (serve.go) runs internal/server on 127.0.0.1
                      (another address only with TLS) and/or a Unix socket, holds the
                      store's LOCK while it runs, and on Ctrl-C lets running requests
                      finish before closing the store. With --mcp it also serves the
                      tools at /mcp (mcphttp.go, MCP "Streamable HTTP"): one JSON-RPC
                      message per POST and one JSON answer, no event stream, no
                      sessions, no question to the app, no search (no model on the
                      server); the token picks the agent as for /v1. tlsauto.go makes the self-signed
                      certificate of `serve --tls-auto` (for containers).
  Dockerfile          the server image: a static build on distroless, non-root, TLS
                      only, everything in /data. The Kubernetes chart lives in its
                      own repository (cheesedb-helm).
```

Encoding is kept separate from file I/O so every byte of the format can be tested without touching the disk. `internal/` prevents other modules importing the building blocks directly.

### How a request flows through the packages

**The store layer** comes first. Every call on an agent handle passes straight through to that agent's ledger:

```
Agent handle (cheesedb)                          one per OpenAgent call
   0. handle or store closed? → ErrClosed      no lock taken: agents never wait on each other
  │
  ▼
That agent's ledger: the flows below
```

**Open an agent: `OpenAgent(token)`**

```
Program
  │  OpenAgent(token)
  ▼
Store
   1. key = SHA-256(token)
   2. take the store lock
   3. key in the map of agents?              no → ErrBadToken
   4. already open? → reuse its ledger       (one ledger per agent: one writer)
      not open?     → ledger.Open(folder)    loads the snapshot, replays the rest (the Open flow below)
   5. count one more handle, release the lock
  │
  ▼
Program gets an Agent handle
```

**Create and delete: `CreateAgent(name)`, `DeleteAgent(token)`**

```
CreateAgent(name)                              DeleteAgent(token)
   1. name 1-127 bytes?  no → ErrBadName          1. key = SHA-256(token); take the store lock
   2. folder = hex(name); take the store lock     2. unknown key → ErrBadToken
   3. folder exists?  yes → ErrAgentExists        3. agent open?  yes → ErrAgentInUse
   4. token = 32 random bytes                     4. rename folder → .tmp-<random>, fsync ──► disk
   5. .tmp-<random>/agent.key = SHA-256(token)    5. forget the key; remove the temporary folder
      fsync, rename into place, fsync ──────► disk
   6. remember key → folder; return the token
```

**Write: `Remember`** (`AddLot` and `Recall` follow the same path)

```
Agent
  │  Remember(data, legs)
  ▼
Ledger (ledger.go, structure.go, state.go)     runs in the caller's goroutine
   1. canonicalLegs: check and sort the legs   bad legs → error, nothing written
   2. take the write lock                      one write per agent at a time
   3. state.checkParents                       unknown or dead parent → error
   4. encodeMemory: legs → structure bytes
  │  AppendBatch(entry)
  ▼
Log (logfile.go)                               still the caller's goroutine
   5. record.New: salt + contentDigest
   6. hand the request to the committer, wait
  │
  ▼
Committer goroutine (one per open log)
   7. gather every request already waiting into one batch
   8. segment full? → write its .seal, create the next .seg ──────► disk
   9. per record: id, prevHash, ChainHash, Encode (crc)
  10. one write + one fsync of the active segment ────────────────► disk
  11. update the offset table and lastHash
  │  reply: id
  ▼
Ledger
  12. state.addMemory: family tree, child links, counters
      (Recall: state.recall walks the children, returns the removed ids)
  13. release the write lock
  │
  ▼
Agent gets the id
```

Disk first, memory second: the state changes only after the fsync has returned, so a crash can never leave memory ahead of the disk.

**Write: `AddLot`** (the same path as `Remember`, minus the leg checks)

```
Agent
  │  AddLot(sourceType, data)
  ▼
Ledger
   1. checkSourceType: 1-255 bytes of UTF-8       bad label → error
   2. take the write lock
   3. encodeLot: label → structure bytes
  │  AppendBatch(entry)
  ▼
Log + committer: steps 5-11 of Remember (salt, digest, id, chain, write, fsync)
  │  reply: id
  ▼
Ledger
   4. state.addLot
   5. release the write lock
  │
  ▼
Agent gets the lot's id
```

**Write: `Recall`**

```
Agent
  │  Recall(id, Fair|Strict, untrusted|erase)
  ▼
Ledger
   1. check mode and reason                       bad value → error
   2. take the write lock
   3. state: is id a lot or memory?               no → ErrUnknownID
   4. encodeRecall: target, mode, reason, cause → structure bytes
  │  AppendBatch(entry)
  ▼
Log + committer: steps 5-11 of Remember. The RECALL record is on disk;
nothing is deleted.
  │  reply: the RECALL record's id
  ▼
Ledger
   5. state.recall:
        mark the target dead (die)
        walk down the child links with a queue:
          die() updates each child's leg counters
          Fair: a child dies when no leg is left alive
          Strict: every descendant dies
   6. reason Erase only:
        ids = the target and every dead lot or memory below it that still has content
        Log.Redact(ids) in the committer: rewrite each segment holding them
          without their content (copy, fsync, rename, fsync folder) ───► disk
        mark them redacted in the state
   7. release the write lock
  │
  ▼
Agent gets the ids of the memories that died
(Untrusted: their content stays on disk until Compact, except what an
 earlier Erase covers: a memory that had outlived an erased source through
 another one is erased as soon as it dies)
```

**Maintain: `Compact`** (only when called; automatic compaction is planned)

```
Agent
  │  Compact()
  ▼
Ledger
   1. take the write lock
   2. ids = every dead lot or memory whose content is still on disk
   3. Log.Redact(ids): same rewrite as an Erase recall ─────────────► disk
   4. mark them redacted
  │
  ▼
Agent gets how many records were erased (family tree, counters and head unchanged)
```

**Read: `Active`** (memory only, no disk)

```
Agent
  │  Active()
  ▼
Ledger
   1. state (read lock): every memory not marked dead, in id order
  │
  ▼
Agent gets a list of ids
```

**Check: `Verify`** (re-reads everything; changes nothing; returns the head fingerprint)

```
Agent
  │  Verify()
  ▼
Ledger → Log.Verify
   1. note the segments and how many records exist right now
      (writes may continue; only these records are checked)
   2. for every segment, read every record from disk ───────────────► disk
        crc + content digest (Decode) → id is next → prevHash links the chain
   3. for every sealed segment:
        no extra bytes after its last record
        matches its .seal file (first id, last id, last chain hash) ◄── disk
   4. the count matches what the log holds
  │
  ▼
Agent gets the head (newest record's chain hash), or ErrCorrupt naming the first problem
```

**Stop: `Close`**

```
Agent
  │  Close()
  ▼
Ledger → Log.Close
   1. tell the committer to stop
   2. wait for it to finish the batch in hand
   3. close every segment file
  │
  ▼
Done. Nothing to flush: every acknowledged record was already fsynced.
```

**Read: `Get`** (`Active` only reads the state)

```
Agent
  │  Get(id)
  ▼
Ledger
   1. state (read lock): is id a lot or memory? alive?
  │  Read(id)
  ▼
Log
   2. offset table: id → (segment, offset)
   3. pread the record from that segment ─────────────────────────► disk
   4. record.Decode: crc and content digest checked
  │
  ▼
Agent gets kind, data, alive
```

**Startup: `Open`**

```
Ledger.Open
   0. read state.snap, if there is one: crc, version, position, state
  │  logfile.OpenAt(dir, opts, position, apply)   with a good snapshot
  │  logfile.Open(dir, opts, apply)               without one, or if OpenAt refuses it
  ▼
Log
   1. check the options, create the folder if new
   2. list the .seg and .seal files; numbering must be 1..N
   3. open the segments (sealed read-only, active read-write)
   3b. (OpenAt only) check the position against the files: sizes,
       each covered segment's first and last record, the seals;
       take its offset table and chain hash
   4. replay every record (OpenAt: every record after the position), in order:
        crc + digest → id is next → prevHash links the chain
        → ledger's state.apply rebuilds the family tree
        → offset table records where it lives
   5. sealed segment ends: compare with its .seal
      active segment ends: cut a torn tail, if any
      last segment already sealed: create the next one
   6. start the committer goroutine
  │
  ▼
Ledger ready (Report says how many records came from the snapshot,
and what was replayed or cut)
```

## 3. Storage: append-only segments on disk, state in memory (with a snapshot on disk)

### On disk: a store folder, one folder of segments per agent

```
<store dir>/                0700 (Windows: this user only), chosen by the developer (no default path in v1)
  LOCK                      held by the one open Store (an OS file lock); empty
  616c696365/               hex of the agent's name ("alice"), 0700
    agent.key               SHA-256 of the agent's token (never the token): version, hash, CRC-32C
    000001.seg  000001.seal ...
    state.snap              snapshot of the state, so Open replays only newer records; only once
                            the log has 1,000 records (see "Snapshots" below)
    index-64656661756c74/   a vector index ("default"), only if one was created (section 9)
      index.meta            dims, encoding, metric, label: version, fields, CRC-32C
      000001.seg  000001.seal ...   the index's own log of VECTOR records
    .tmp-index-<random>/    only during an index create or drop; opening the agent removes leftovers
  .tmp-<random>/            only during a create or delete; Open removes leftovers
```

- Each agent has its own directory, named by the hex of its name. Hex uses only `0-9a-f`, so no `/` or `..` can escape the store folder, and distinct names stay distinct on case-insensitive file systems (`A` = `41`, `a` = `61`).
  - Names are 1-127 bytes (254 hex characters, under the 255-byte file name limit) and are compared byte by byte.
  - The picture labels the directory `alice/` for readability; on disk it is `616c696365/`.
- **Creating an agent** builds its folder under a short random temporary name (`.tmp-` plus 16 hex characters; a name derived from the agent's would exceed 255 bytes), writes and fsyncs `agent.key`, then renames the folder into place. A crash leaves no agent or a complete one.
- **Deleting an agent** renames its folder to a temporary name (the agent disappears in one atomic step), then removes it.
- **One Store per folder (file lock).** `cheesedb.Open` first takes an exclusive OS lock on `LOCK`, without waiting. A second Open, from another process or the same one, gets `ErrLocked` until `Close`. The lock comes before anything else because Open deletes leftover `.tmp-` folders, which could otherwise be another process's create still in progress.
  - macOS, Linux and the BSDs use `flock(2)`. Windows opens the file with sharing switched off, its own exclusive lock. Both are standard library calls.
  - The lock belongs to the open file, so the OS releases it when the process exits or crashes (even `kill -9`). No stale lock is ever left to clean up by hand; the empty `LOCK` file stays.
  - Systems with neither (for example Solaris, AIX) get no lock (README Limits).
  - Locks on network file systems (NFS, SMB) may not work; use a local disk.
- **`cheesedb.Open`** then reads every `agent.key` into an in-memory map from token hash to folder. A missing or damaged key is `ErrCorrupt` for the whole store, rather than silently hiding that agent.
- **One ledger per agent:** the store keeps a list of open agents, guarded by one in-memory lock that is held only to create, open, close or delete an agent. Opening an agent twice gives two handles on one ledger, so there is never a second writer. An agent's reads and writes never take the store's lock. Closing an agent's last handle waits for its write in progress (an Embed or a Compact can take a while), so it runs without the store's lock: meanwhile the agent is listed as closing, `OpenAgent` for it waits, and `DeleteAgent` refuses.
  - The first open of an agent replays its log WITHOUT that lock, which matters when one agent takes seconds to replay. The agent is listed in a third in-memory map, `opening`, for as long as the replay runs (nothing on disk; the entry is gone when the replay ends or the process exits). Opens of other agents never look at it. A second open of the same agent finds it there, waits, and shares the same ledger, or the replay's error, so a log is never replayed twice and never gets a second writer. `DeleteAgent` refuses an agent that is opening, and `Store.Close` waits for each replay in progress, which then closes its own ledger.
- Inside it, the agent's log is split into numbered **segment** files: `000001.seg`, `000002.seg`, ... Together they form ONE log: ids and the hash chain run on from one segment into the next.
- Exactly one segment is **active**: the highest-numbered one. New records are only ever appended to its end ("append + fsync" in the picture).
- When the next batch would not fit in the active segment, the segment is **sealed**: nothing is ever appended to it again. The next segment is created, and the directory is fsynced so the new file survives a crash. A batch never spans two segments.
- Sealing writes a **seal file** next to the segment (`000001.seal` for `000001.seg`) BEFORE the next segment is created; see "Seal files" below. The segment's records need no extra fsync, because every batch was already fsynced. Sealed segments are opened read-only.
- If creating the next segment fails, the log is broken until reopened, the same rule as a failed write (section 6).
- On Windows, every directory fsync is skipped: `os.File.Sync` on a directory returns "Access is denied", so `syncDir` is a no-op there (README Limits). That covers the directory entries for new segments, renames and seal files. NTFS journals metadata, but those entries are not guaranteed on disk when the call returns.
- Records are never edited in place. The only rewrite is redaction (section 7), and it rewrites a single segment.
- Record types: `1 = LOT`, `2 = MEMORY`, `3 = RECALL`, `5 = SCOPE` (section 10), and `4 = VECTOR`, which appears only in vector index logs (section 9).
- IDs are 1, 2, 3, ... per agent and assigned by the log, never by a caller. A record's parents always have smaller IDs, so ID order is a topological order.

Why segments (real-world term: a **segmented log**, as in Kafka or etcd's WAL):
- Redaction rewrites one segment instead of the agent's whole history.
- A crash can only tear the active segment; sealed ones were fully fsynced before the next one existed.
- Later (v3), snapshots and log shipping can work segment by segment.

**Segment size** (`Options.SegmentSize`): default **64 MiB**.
- Minimum `MaxBatchBytes` (1 MiB + 8), so any batch fits in a fresh segment and no segment ever grows past its limit.
- Maximum 1 GiB, so an offset inside a segment fits in a `uint32`.
- Invalid options are refused before anything is created on disk.

**Open files:** every segment file stays open while the log is open, so `Read` is one `pread`. Many agents times many segments can hit the OS open-file limit (often 256 per process on macOS, see `ulimit -n`). Fine for now; a later fix is an LRU cache of open segment files, opening sealed ones on demand.

**Known limit:** deleting the newest segment(s), or every segment, leaves a log that looks valid, just shorter. Nothing inside the files can prove records are missing from the end. That needs a head hash kept elsewhere (v2: signed checkpoints sent to an external witness).

**Why the log always starts at segment 1:** records are never removed, so no segment ever becomes empty enough to delete. A log that starts above 1 has lost its first files, and `Open` returns `ErrCorrupt`.

**Future (v3): deleting old segments.** Once snapshots exist, segments older than the snapshot could be deleted (log truncation, as PostgreSQL does with WAL files after a checkpoint, or Kafka by retention). Then:
- numbering may start above 1, but must still be consecutive;
- a deliberate cleanup must be provable, or it looks exactly like lost files. The snapshot (or a marker written before deleting) records where the log now starts: first segment, first id, and the chain hash before it. Replay checks the first segment against it. Seal files help, since they record each segment's first and last id.

**Seal files.** Each sealed segment has a small separate file recording what it holds, so it can be checked on its own. It is a separate file rather than a footer, so segments stay "records only" and replay needs no special case.

```
offset  size  field
0       1     version        currently 1
1       8     first id
9       8     last id
17      32    chain hash of the segment's last record
49      4     CRC-32C over bytes 0-48
```

- **Written atomically:** temporary file, fsync, rename, fsync the directory. A crash leaves the whole seal or none.
- **Written before the next segment is created.** So a crash between the two leaves a last segment that already has a seal. `Open` treats it as sealed, creates the next segment, and sets `Report.ResumedRollover`.
- **Checked on every `Open` and by `Verify`.** Every segment except the last must have a seal matching its first id, last id and last chain hash. A seal with no segment is also `ErrCorrupt`.
- **Redaction never invalidates a seal,** because it does not change chain hashes.

### In memory: rebuilt on open, from a snapshot and the log

The log is the truth. On open, the engine rebuilds the current state (which memories are alive) in memory by **replaying** the records in order. This pattern is called event sourcing. A **snapshot** (`state.snap`, below) saves the state, so Open replays only the records written after it. The snapshot is a shortcut, never the truth: if it does not match the log, it is thrown away and the whole log is replayed.

| Structure | Holds | Used for |
|---|---|---|
| Family tree | each node's legs (each leg a list of parent ids) and its children | walking from a recalled node to everything that depended on it |
| Leg counters | per memory: how many legs are still alive, and its status (alive or dead) | Fair recall: a memory dies when its count reaches 0 |
| Offset table | a dense slice indexed by `id - 1`, each entry `(segment, offset)` | reading any record from disk in O(1) |

Only ids, links, counters and positions are kept in memory. Memory content stays on disk and is read on demand through the offset table.

The picture shows the reference example after `Recall(C, Fair)`. Lots A=1, B=2, C=3. M1=4 has two legs, `[A]` or `[B]`. M2=5 has one leg `[C]`. M3=6 has one leg needing M1 AND M2.

| id | memory | legs alive | status | why |
|---|---|---|---|---|
| 4 | M1 | 2 of 2 | alive | C is not in either leg |
| 5 | M2 | 0 of 1 | dead | its only leg needed C |
| 6 | M3 | 0 of 1 | dead | its only leg needed M2 |

The offset table in the picture: `1 -> (1, 0)`, `2 -> (1, 312)`, `3 -> (1, 590)`, `4 -> (2, 0)`. Record 1 is 312 bytes long, so record 2 starts at byte 312 of segment 1. Record 4 is the first record in segment 2. (These numbers are only illustrative; real segments hold far more than three records.)

In Go (`internal/ledger/state.go`):

```go
nodes []node  // nodes[id-1]; every record has one, RECALLs too, so lookup stays a slice index
type node     struct { kind; dead bool; legs []leg; aliveLegs uint32; children []childRef }
type leg      struct { parents []ID; deadParents uint32 }  // alive while deadParents == 0
type childRef struct { child ID; leg uint32 }               // "child depends on me through its leg number leg"
```

**Worked example: the state after `Recall(C, Fair)`.** This is exactly what sits in memory, written as Go values. Kind 1 = lot, 2 = memory, 3 = recall. Legs are counted from 0 in the code.

```go
nodes = []node{
  /* id 1, A  */ {kind: 1, dead: false, children: []childRef{{child: 4, leg: 0}}},
  /* id 2, B  */ {kind: 1, dead: false, children: []childRef{{child: 4, leg: 1}}},
  /* id 3, C  */ {kind: 1, dead: true,  children: []childRef{{child: 5, leg: 0}}},

  /* id 4, M1 */ {kind: 2, dead: false,
                  legs: []leg{{parents: []ID{1}, deadParents: 0},
                              {parents: []ID{2}, deadParents: 0}},
                  aliveLegs: 2,
                  children: []childRef{{child: 6, leg: 0}}},

  /* id 5, M2 */ {kind: 2, dead: true,
                  legs: []leg{{parents: []ID{3}, deadParents: 1}},
                  aliveLegs: 0,
                  children: []childRef{{child: 6, leg: 0}}},

  /* id 6, M3 */ {kind: 2, dead: true,
                  legs: []leg{{parents: []ID{4, 5}, deadParents: 1}},
                  aliveLegs: 0},

  /* id 7     */ {kind: 3},   // the RECALL record
}
```

How to read it:
- The list position is id - 1: `nodes[0]` is id 1, and `nodes[3]` is id 4 (M1).
- `{child: 4, leg: 0}` on A means "memory 4 was learned from me, through its leg 0".
- Lots never have legs, so their `legs` and `aliveLegs` stay empty and 0. Fields left out are empty or zero.
- How it got here:
  1. C died, so M2's leg 0 got `deadParents` 0 -> 1. That leg died, so M2's `aliveLegs` went 1 -> 0 and M2 died.
  2. In the same way, M3's leg 0 died and M3 died.
  3. M1 is not below C, so it was never visited.

**Why the counters** (`deadParents`, `aliveLegs`): without them, deciding whether a child survives means re-checking every parent of every leg. With them, each link touched costs one small update (engineering target 3: fast recall).

**Recall** walks down the child links with a queue, a to-do list of nodes still to visit (breadth-first search), never recursion. Recursion keeps one waiting call per level of depth; Go allows that up to 1 GB, but the queue has no depth limit at all (a 100,000-deep chain is tested). The work is proportional to the nodes reached, never a scan of everything.
- When a node dies, each child's leg that lists it gets `deadParents++`. On 0 -> 1 that leg has just died, so the child's `aliveLegs--`. Counters are updated in both modes.
- **Fair:** a child dies when `aliveLegs` reaches 0.
- **Strict:** every descendant dies. The walk also passes THROUGH nodes that are already dead, because an earlier Fair recall may have killed a node while one of its children survived on another leg.
- Recalling an already-recalled node is allowed: Fair then Strict on the same lot can remove more.

**Rules.**
- `Remember` refuses:
  - no legs, or an empty leg;
  - the same parent twice in one leg, or two identical legs;
  - an unknown id, or a RECALL record as a parent;
  - a dead parent.
- `Recall` accepts only a lot or memory.
- On replay, a record that breaks any of these rules is `ErrCorrupt`.

**One write at a time per agent.** `Remember` checks that its parents are alive and then appends. A write lock is held across check -> append -> state update, so a `Recall` can never slip in between. Readers use a separate read/write lock and never wait for an fsync.
- Cost: within one agent, writes do not share fsyncs.
- Provision for multiple writers later: `state` does no I/O and takes no locks, so its checks and updates could move into the committer and run in id order. Replay would then need a "born dead" rule for a memory whose parent died just before it.

### Snapshots (`state.snap`)

Replaying 1M records took 0.76 s, paid on every `cheesedb` command and MCP tool call, since each opens the store again. A snapshot cuts that to about 0.1 s (`BENCHMARKS.md`).

**What it holds.** No content: only ids, kinds, flags, scopes, expiries and legs, so erased text never ends up in it. Not even scope names, which are content: they are read back from their SCOPE records on load (section 10).

```
magic        8 bytes, "cdbsnap\0"
version      1 byte, currently 3
position     records covered; chain hash of the last one; per covered segment:
             its size, its record count, the chain hash of its last record,
             and the gaps between its record offsets (the offset table)
nodes        per node: kind and flags (dead, content erased) in one byte;
             for a lot or memory, its scope (SCOPE record id) and effective
             expiry; for a memory, then its role (1 byte) and its legs encoded as in a MEMORY
             record; for a scope, its parent and kind
erase        the erase targets (ids recalled with Erase)
causes       per recalled item that has one, in id order: the item, the RECALL
             record that removed it, and the cause (see section 4)
outdated     per hidden memory, in id order: the memory, the outdated RECALL
             record that hides it, and the newer memory (0 = retired)
crc          CRC-32C over everything before it
```

Children and leg counters are not stored. Load rebuilds them from the legs and the dead flags: a leg's dead-parent count is the number of its parents that are dead.

**When it is written.** By `Close`, when at least 1,000 records (`snapshotEvery`) are newer than the snapshot on disk. Written like a seal: temporary file, fsync, rename, fsync the folder. A crash leaves the old snapshot or the new one. A snapshot that cannot be written is skipped; `Close` still succeeds, and nothing is lost, since the snapshot holds nothing the log does not.
- Writing one for 1M records takes about 80 ms, so a command that adds one record and exits pays it once every 1,000 runs.
- After a redaction that failed part way, the state may not say which records are erased, so no snapshot is written until the next open.

**Erase and Compact delete it first.** A redaction rewrites segments and moves records, and the snapshot says which records still have their content. So `state.snap` is deleted (and the folder fsynced) before the first segment is rewritten. A crash in between leaves no snapshot, and the next Open replays everything and finishes the erase. `Close` then writes a fresh one.

**How Open checks it** (`logfile.OpenAt`). Before anything is used:
- the file: magic, version, crc, and a state that replay could have built (every parent a lot or memory, no live memory without a live leg, every erase target dead, every link allowed between its scopes, no expiry later than the legs allow);
- each covered segment: exactly the saved size (the last one may have grown since), its seal (for all but the last), and two records read and checked (crc, digest, id, chain hash): the first must link to the previous segment's last hash, the last must have the saved chain hash and end exactly at the saved size.

Then only the records after the snapshot are replayed, and the chain check runs on unbroken from the saved hash. A torn tail after the snapshot is cut, as in a full replay.

**Any failure means a full replay,** exactly as without a snapshot, and the bad file is deleted: a damaged, truncated or empty file, an unknown version, a covered segment missing or of another size, a log shorter than the snapshot (restored from an older backup), a snapshot copied from another agent (same sizes, other chain hashes), or a record after it that no longer applies. `Report.Snapshot` says how many records came from the snapshot (0 for a full replay).

**Why the size check is enough for redaction.** A redaction always makes its segment shorter (the salt alone is 16 bytes), so a snapshot taken before one, for example by an older cheesedb that knows nothing of snapshots, fails the size check, or, if the segment grew back, the last-record check.

**What a snapshot does not check: the records in the middle of a covered segment.** See section 6. `Verify` reads them all.

## 4. Record format

A record is an 8-byte prefix (`length`, `crc`) followed by a body. The body has three parts, matching the picture:

| Part | Holds | On redaction |
|---|---|---|
| Fixed header | version, type, id, hashes, reserved fields | kept |
| Structural section | what replay needs to rebuild state: a MEMORY's legs, a RECALL's target, mode, reason and cause (the cause only when one was given), a LOT's source type, the scope and expiry of a LOT or MEMORY, a SCOPE's parent and kind | kept |
| Content section | 16-byte random salt, then the data (what the lot or memory says) | removed |

Splitting structure from content means erasing what a memory *says* never erases *where it came from*, nor *why it was removed*: a RECALL's cause is structure. After redaction, replay can still rebuild the family tree, and Strict recall can still walk ancestry through a redacted memory.

All integers little-endian (least significant byte first).

```
offset  size  field
0       4     length         bytes in the body (everything after crc)
4       4     crc32          CRC-32C over length + body
--- body part 1: fixed header, always 158 bytes ---
8       1     version        format version, currently 2
9       1     type           1=LOT 2=MEMORY 3=RECALL 4=VECTOR (index logs only) 5=SCOPE
10      8     id             monotonic uint64
18      32    prevHash       chain hash of the previous record (zeros for record 1)
50      4     keyID          reserved for encryption, 0 in v1
54      4     signerKeyID    reserved for signing, 0 in v1
58      64    signature      reserved for Ed25519, zeros in v1
122     32    contentDigest  SHA-256(content section)
154     8     written        when the record was written, unix milliseconds
162     4     structLen      size of the structural section in bytes
--- body part 2: structural section (kept forever) ---
166     s     structure      encoding per record type
--- body part 3: content section (removed by redaction) ---
166+s   n     content        16-byte random salt, then the data
```

- `content size = length - 158 - structLen`.
- **`written`** is stamped by the committer, once per batch: `max(clock, written of the record before)`. It therefore never goes down along the log, and replay and `Verify` refuse a log where it does. Replay reads it from the record, never from the clock, so replay stays deterministic. Because time grows with id, a time range is an id range.
- Maximum body size: **1 MiB**. A larger length field is treated as damage.
- Per-record overhead: 166 bytes plus the 16-byte salt. 72 of those bytes are reserved fields (encryption and signing).
- `structLen` is always the last header field.
- The record package stores the structural section as opaque bytes. `internal/ledger` gives them meaning, with every integer a uvarint (variable length: small numbers take 1 byte):

```
LOT     scope, expires, then the source type text (1-255 bytes, UTF-8)
MEMORY  scope, expires, role (1 byte: 0 memory, 1 summary), then legCount, then per leg: parentCount, parent ids (sorted ascending)
RECALL  target id, mode (1 = Fair, 2 = Strict), reason (1 = untrusted, 2 = erase, 3 = expired, 4 = outdated),
        cause (id of the lot or memory that showed the target was wrong, 0 = none;
        for outdated, the newer memory that replaces the target, 0 = retired).
        An outdated recall kills nothing: the memory stays alive and readable but leaves
        Active and Search while its replacement is alive. A Fair untrusted recall whose
        target is an outdated RECALL record undoes it.
SCOPE   parent (id of a SCOPE record, 0 = root), kind (1 byte: 1 plain, 2 tenant, 3 shared)
        content: the scope's name, e.g. "acme" (so an erase can remove it)

scope    id of the SCOPE record the lot or memory is in, 0 = the root scope
expires  unix seconds, 0 = never
```

- Parent ids are absolute, not deltas: a record's own id is assigned by the committer after encoding.
- Each leg's parents are sorted, so each leg set has exactly one encoding.
- Decoding refuses anything the encoder never writes: trailing bytes, zero legs, an empty leg, unsorted or repeated parents, a parent id of 0 or not below the record's own id, identical legs, counts larger than the bytes left, a scope not below the record's own id, an expiry past 2106 and an unknown scope kind.
- **A record whose crc matches but which cannot be read** (an unknown version or type, say from a newer cheesedb) is `ErrCorrupt`, never a torn tail: a crash cannot leave a record with a matching crc, so cutting it would delete good records.

### What each protection is for

| Mechanism | Catches | Does not catch |
|---|---|---|
| `crc32` (over length + body) | accidents: torn writes, flipped bits | deliberate edits (anyone can recompute a crc) |
| `contentDigest` | content changed without updating its digest | an edit that also rewrites the digest |
| chain hash | any edited, inserted, removed or reordered record, even with its crc and digest recomputed | the chain rebuilt after an edit; the newest record edited or removed (nothing points back to it). v2 adds signatures and an external witness. |

### Salt and digest

`contentDigest = SHA-256(salt || data)`, and the salt is the first 16 bytes of the content section.
- While content exists: verification recomputes the digest from the content and compares.
- Without the salt, anyone could guess content ("user lives in Pune"), hash it and compare with the digest. Once redacted, the salt is gone along with the content, so the digest reveals nothing.
- The salt is generated at write time and stored, so replay never needs randomness.
- Every live record has at least the salt in its content section, even if it has no data. So an empty content section always means redacted.

### Chain hash

Each record's **chain hash** (`Record.ChainHash()`, its "fingerprint") is SHA-256 over these fields, concatenated in on-disk order and encoded as on disk: version, type, id, prevHash, keyID, signerKeyID, contentDigest, written, structLen and the structural section. So a record's time, scope and expiry cannot be changed without breaking the chain.

- **Writing:** the committer puts the previous record's chain hash into each record's `prevHash` (zeros for record 1). Each record is therefore locked to everything before it.
- **`Open`:** replay recomputes every chain hash and compares it with the next record's `prevHash`. A mismatch is `ErrCorrupt`, never a torn tail, because a crash cannot produce a valid record with a wrong link. The cost is about 25% slower startup (`BENCHMARKS.md`). With a snapshot, this runs only for the records after it, starting from the saved hash; older records get the checks in "Snapshots" (section 3) and are re-hashed by `Verify`.
- **`Verify()`:** re-reads every segment from disk and repeats all checks: crc, content digest, ids, chain and seals. It catches files changed after `Open`, and it works while appends continue. It returns the **head fingerprint** (the newest record's chain hash; zeros for an empty log).
- **Not detectable from the files alone:**
  - an edit followed by rebuilding every later link;
  - an edit or removal of the newest record(s), since nothing points back to them.

  In every such case the **head** (the newest record's chain hash) changes, so a copy of the head kept elsewhere catches it. v2 automates this with signatures and a witness. `TestLimitsOfTheChain` documents these limits.

This is what protects a memory's parents. The crc can be recomputed by anyone, and `contentDigest` never looks at the structure, so an edited leg list with a fresh crc still decodes. Only the chain hash changes. A test shows exactly this.
It does NOT cover length, crc, content or signature:
- length, crc and content change when a record is redacted, and the chain must survive that;
- the structural section never changes and replay trusts it, so the chain must protect it;
- the signature (v2) will sign this hash, so it cannot be part of it.

## 5. Reading a record

By id: look up `(segment, offset)` in the offset table, then read from that segment file at that offset (`pread`, Go's `ReadAt`).

1. Read 8 bytes: `length` and `crc`.
2. Check the length is possible (158 to 1 MiB).
3. Read `length` more bytes.
4. Recompute the crc over length + body and compare.
5. Check the fields mean something valid: known version and type, `written` not negative, `structLen` fits inside the body, content empty or at least 16 bytes, digest matches.

## 6. Crashes and corruption

A record is **bad** if its header is short, its length runs past the end of the segment, or its crc fails.

Before an fsync completes, the disk may save a write's blocks in any order. So a crash during a batch can leave `[good][garbage][valid-looking record]`, and none of the records from the garbage onward were acknowledged. That can only happen at the end of the active segment.

| Situation | Meaning | Action |
|---|---|---|
| Active segment: bad region (first bad record to end of segment) no larger than one batch (`MaxBatchBytes` = 1 MiB + 8) | the unfinished last batch of a crash | truncate it, report how many bytes were dropped |
| Active segment: bad region larger than one batch | damage a crash cannot cause | `Open` returns `ErrCorrupt`, files left untouched |
| Any bad record in a sealed segment | damage a crash cannot cause (it was fsynced before the next segment existed) | `ErrCorrupt` |
| A missing segment number (e.g. `000001`, `000003`) | a lost file | `ErrCorrupt` |
| An empty segment that is not the last | rollover only happens when the active segment holds records | `ErrCorrupt` |
| An empty last segment | a crash right after a rollover | fine; the next record goes there |
| A valid record whose `prevHash` does not match the chain | an edited, removed, inserted or reordered record | `ErrCorrupt` |
| A record whose crc matches but that cannot be read (unknown version or type, impossible fields), anywhere | written whole, so not a crash: a newer format, a bug or a forgery | `ErrCorrupt`, files left untouched (never cut as a torn tail) |
| A valid record written before the one ahead of it (`written` goes down) | reordered or forged records | `ErrCorrupt` |
| A sealed segment with no seal, a damaged seal, or one that does not match | lost or edited file | `ErrCorrupt` |
| A seal with no segment | the segment was deleted | `ErrCorrupt` |
| The last segment already has a seal | a crash after sealing, before the next segment was created | fine; `Open` creates the next segment (`Report.ResumedRollover`) |
| A read error from the OS (not damaged bytes) | the disk or OS failed | return the error; never truncate |
| A valid record with the wrong id, including segment N+1 not starting at segment N's last id + 1 | damage or a bug | `ErrCorrupt` |

Known ambiguity: real damage inside the last ~1 MiB of the active segment looks like a torn batch, so those records are dropped (and reported) instead of failing loudly. Before cutting, `Open` appends one line (segment, offset, bytes cut, cause; no time stamp, since replay never reads the clock) to the file `cuts` in the agent's folder and fsyncs it, so every later `Open` reports the cut in `Report.Cuts`, not only the one that made it. The file holds no record content, so erasure never has to reach it. Batch commit markers could remove the ambiguity itself later.

**With a snapshot** (`state.snap`, section 3):

| Situation | Meaning | Action |
|---|---|---|
| A torn tail after the snapshot | a crash during the last batch | the snapshot is used; the tail is cut as above |
| Snapshot damaged, truncated, empty or of an unknown version | a crash cannot cause it (it is renamed into place), so disk damage or an edit | full replay; the file is deleted |
| A covered segment missing, of another size, or not matching its seal | the log changed after the snapshot (a redaction, a restore, damage) | full replay, which then finds out what is wrong; the file is deleted |
| A covered segment's first or last record does not match the saved chain hashes | a snapshot from another agent, or another history | full replay; the file is deleted |
| The log is shorter than the snapshot | the log was restored from an older copy, or its newest records removed | full replay; the file is deleted |
| A crash between deleting the snapshot and an erase's rewrite | normal | full replay; the erase is finished (`Report.FinishedErase`) |
| A crash while writing a snapshot | normal | the old snapshot (or none) is used; the `.tmp` file is removed |
| **A record in the middle of a covered segment damaged or edited, same size** | disk damage or an edit | **not seen by `Open`**: the snapshot is used. `Get` of that record and `Verify` return `ErrCorrupt` |

**The guarantee that changed.** Without a snapshot, every `Open` re-reads and re-hashes every record, so a damaged or edited log never loads. With one, `Open` reads only each covered segment's size, seal, first and last record, and the records after the snapshot. Damage or an edit in the middle of a covered segment that keeps its size is found by reading that record (`Get`, an erase) or by `Verify`, not by `Open`. `Verify` is now the full check: run it to be sure a store is intact (`TestSnapshotOpenSkipsOldRecords`).

**Durability and group commit:** one committer goroutine per open log owns all writes.
1. Callers hand records to it and wait. Salt, digest and validation run in the caller's goroutine first.
2. It takes the first waiting request plus everything else already waiting, up to `MaxBatchBytes`.
3. If the batch does not fit in the active segment, it seals that segment (writes its seal file) and starts a new one first.
4. It assigns ids in order, links each record into the hash chain (`prevHash`), does one `write` to the active segment, then one `fsync`.
5. Only then does it answer each caller with its ids, and only then is the in-memory state updated. Nothing is acknowledged before the fsync that covers it has returned.

No timers: under light load a batch is one record, so there is no added delay; under load, requests pile up during the previous fsync and share the next one. `fsync` costs milliseconds while encoding costs nanoseconds, so this is the main throughput lever.

If a write, fsync or rollover fails, the log refuses all further writes until it is reopened. Retrying fsync is unsafe: the OS may already have dropped the unsaved data and report success the second time (PostgreSQL's "fsyncgate", 2018). Reopening replays the segments and finds out what really survived. When a segment file is created, its directory is fsynced too, so the file's existence survives a crash.

**Single writer:** one process writes an agent's log, enforced by the store's file lock (section 3): a second process cannot open the store at all.

## 7. Redaction

Redaction erases a record's content while keeping its place in the log, its structure and its link in the hash chain.

```
before:  [length|crc] [header] [structure: legs, ...] [salt + data]
after:   [length|crc] [header] [structure: legs, ...]
```

- Header and structural section kept; salt and data dropped; `length` and `crc` recomputed. The chain hash is unaffected.
- **Empty content means redacted.** A live record always has at least the salt, so no separate flag is needed and no contradictory state can exist.
- **How a segment is rewritten** (`internal/logfile/redact.go`). The record got shorter, so the segment that holds it is rewritten:
  1. copy it to `NNNNNN.seg.tmp` without the erased content; unchanged records are copied byte for byte;
  2. fsync the copy;
  3. rename it over the segment (atomic);
  4. fsync the directory;
  5. swap the open file and update the offsets of records that moved.

  A crash before the rename leaves a `.tmp` file that `Open` removes, and the original is intact. Other segments are not touched. A sealed segment stays sealed, and its seal stays valid, because first id, last id and last chain hash do not change.
- **The committer does the rewrite,** so it never overlaps with appends. `Read` holds the read lock through its `pread`, so the swap (under the write lock) never pulls a file or an offset out from under a read. `Verify` opens each segment by name, so it reads one consistent version even if a rewrite happens meanwhile.
- **Later records in that segment move to smaller offsets;** their offset table entries are updated. Their ids never change.
- **What gets erased.** `Recall(x, ..., Erase)` erases the content of x and of every **dead** lot or memory below x, through any leg, including ones that died earlier. Memories still **alive** through another source keep their content.
  - Example: erasing B with Fair leaves M1's text, because M1 is still learned from A.
  - `Recall` returns only after the content is gone from the live files.
  - `Get` then returns `Item.Redacted = true` and no data.
- **Untrusted recalls** keep their content until **`Compact()`**, which erases the content of every dead record that still has it. It runs only when called; **automatic compaction is planned for later** (roadmap). Compaction leaves the family tree, counters, liveness and the head fingerprint unchanged (`TestCompact`).
- **A crash between an Erase recall and its rewrite** is finished by the next `Open` (`Report.FinishedErase`). It finds the content still due with one pass in id order over the erase targets. Erasing is idempotent: erasing an already-erased record changes nothing.
- **Old backups, snapshots and copies still hold the content,** and SSDs may keep old blocks (README Limits).
- **v1 limit:** anyone with file access can redact a record, and `Verify` still passes. Signatures (v2) close this.

## 8. Distribution (future design, nothing built)

### Level 1: no master, one writer per agent (fits the current design, planned for v3)
- Each agent log (its directory of segments) is self-contained, so it is a natural **shard**. Agents are placed on nodes by consistent hashing of the agent ID; no central coordinator.
- Each agent log has one writer at a time and is replicated by **log shipping**. Matching head hashes prove replicas are identical.
- Needed later: a leader term for safe failover (a new record type, no format change), quorum durability, redaction propagated to every replica, a directory from token hash to node.
- Never split one agent's log across machines: recall cascades would hop between nodes.

### Level 2: many writers for one agent (leaderless, not planned)
- The current format cannot do this: dense IDs and a single chain would fork if two replicas wrote at once.
- The model suits it anyway: records only grow and recall is permanent, so replicas could merge by set union and compute identical liveness (a CRDT). The rule "Remember rejects dead parents" becomes "rejects parents known to be dead locally".
- It would need: IDs as (replica, sequence), the hash chain becoming a hash DAG, and replay in causal order.
- Only worth it for local-first agents (for example offline laptop plus server).
- Hedge: keep parent references as one `uint64` that could later hold replica bits.

### Rules that keep both options open (follow now)
1. Each log is self-contained: nothing refers to another agent's log.
2. Replay is deterministic: same log gives the same state; no clock or randomness during replay.
3. Records are identified by `id`, never by byte offset (offsets change after redaction).
4. Redaction is deterministic: same input gives the same output segment.

## 9. Vector indexes

An agent can have vector indexes, to find lots and memories **by meaning**. The caller computes a vector (an embedding) for a lot or memory with its own model and stores it with `Embed`; `Search` returns the ids closest to a query vector, best first. cheesedb never calls a model.

An agent that never creates an index runs none of this: its files, its head fingerprint and every existing call are exactly as without indexes. The only added cost is one directory listing when the agent opens.

### Layout: a second log per index

Each index is a folder inside the agent's folder (section 3), named `index-` plus the hex of the index name (1-100 bytes), holding:

- `index.meta`, written once at creation: version, `dims` (1-8192 values per vector), encoding (1 = float32), metric (1 = cosine), a label of up to 255 bytes (for example the embedding model's name; never interpreted), CRC-32C. It is written into a temporary folder `.tmp-index-<random>`, fsynced, and the folder is renamed into place, so an index exists completely or not at all. The temporary name never ends in `.tmp`, which the log would try to remove as a file.
- its own log, written by the same `internal/logfile` code as the main log, with the same options (segment size): segments, seals, group commit, fsync, torn-tail recovery, hash chain and redaction all apply unchanged. It has its own ids, starting at 1, and its own head (`VerifyIndex`).

The log's segment scan only looks at files ending in `.seg`, `.seal` and `.tmp`, so it never sees index folders; versions without indexes open a store that has them (tested).

Vectors are not stored in the main log, for four reasons:

- every open would replay and hash them (a 768-value vector is about 3 KB, ten times a typical memory record);
- `Get` would read them with every memory;
- re-embedding with a new model would change the main head, which should change only when knowledge changes;
- older versions would refuse a main log with an unknown record type.

### The VECTOR record

Record type 4, written only to index logs. The ledger refuses it in a main log (`ErrCorrupt`).

```
structure:  target id (uvarint): the lot or memory in the MAIN log
            tag (8 bytes): the first 8 bytes of that record's chain hash
content:    16-byte salt, then dims x 4 bytes (float32, little-endian)
```

The vector is content, so redaction removes it and keeps the link: after an erase, the record still says "there was a vector for memory 41". On load the content must be empty (redacted) or exactly `dims x 4` bytes of finite values forming a vector of length 1.

The tag ties the vector to one exact record, not just to an id. Ids are only unique within one history: if the main log is restored from an older copy and the index is not, the next lot gets the id of a lost one, and an id-only vector would quietly describe the wrong item (and keep the lost item's vector on disk with nothing to erase it). A chain hash differs for every record of every history, so a tag that does not match marks the index as written against other files. Eight bytes are plenty to catch a mix-up; the tag is a consistency check, not a defence against someone who can rewrite the files (the chain hash covers no secret, and the salted digest inside it leaks nothing). Checking it costs one main-log read per vector, at `Embed` and when the index is loaded.

Vectors are checked and scaled to length 1 before they are written (NaN, infinity, all-zero or wrong-length vectors are refused). Cosine similarity is then a plain dot product, and replay reads the stored values without recomputing anything.

### The main log is the truth

1. A recall is written to the main log first; the indexes follow it.
2. A vector whose target is dead is never searchable; a vector whose target was erased is erased.
3. A lot or memory without a vector is fine: search does not find it until it is embedded.
4. An index that cannot be loaded or written never stops the agent opening; only that index's calls fail. Erase and Compact are refused (before writing anything) until the index is dropped, because they could not erase its vectors. The same goes for a dropped index whose folder could not be deleted yet (below).
5. After a failed write to an index log (a full disk, for example), the index is closed and read again from disk on its next use. Some records of the failed write may have reached the disk; reading the log again is the only way to know which, so an Erase can find them.

### In memory

An index is loaded the first time it is used (`Embed`, `Search`, `Indexes`, `VerifyIndex`, an Erase, `Compact`), by replaying its log. It is one flat block of one-byte values (int8, "scalar quantization"), one row per embedded target, plus a table from target id to row (`internal/vecindex`). Each row keeps a scale (value ≈ scale × byte) and a **slack**: the length of what the rounding left over. By the Cauchy-Schwarz inequality, for any query of length 1 the score from the bytes is within the slack of the exact score. The exact float32 values stay only on disk.

- **Search** is exact, in two passes. The first computes an estimate for every row from its bytes (split across CPU cores when there are many rows) and keeps the best `k` sure scores (estimate minus slack) in a small heap; the `k`-th of them is the bar. The second reads, from the index log on disk, the exact float32 vector of every row whose estimate plus slack reaches the bar, and scores those exactly. A row below the bar cannot beat `k` rows that are sure to score more, so the answer is the one a float32 scan of every row would give. The slack also covers float32 rounding in both sums. On ordinary embeddings the second pass reads a handful of vectors. The search holds the index's read lock throughout, and a vector always leaves the index before its record is erased, so every record it reads still has its values. Equal scores are ordered by id, so the answer is deterministic. Results are then checked against the ledger's state, so an item that died a moment earlier is never returned. If one was dropped that way, the search waits for the recall that killed it (which removes its rows before letting go of the write lock) and runs again, so it still returns `k` live results; after three tries it returns what it has.
- **Removing** a row moves the last row into its place (swap-remove). There is no "deleted" flag: a recalled item's vector is gone from memory at once.
- **Replacing** a vector overwrites its row. The old record goes on a stale list.

The stale list holds VECTOR records whose content is still on disk but which are no longer searchable (target dead, or replaced). Compact and Erase redact from it.

### Flows

**Embed** holds the agent's write lock from the "is it alive?" check to the in-memory update, exactly like `Remember`, so a recall cannot kill the target in between. The vector is appended to the index log (fsync), then becomes searchable. `EmbedBatch` checks every item first, then writes them in batches of at most `MaxBatchBytes`.

**Recall** removes the rows of everything that died from every loaded index, right after the state is updated. Indexes not loaded yet need nothing: loading skips dead targets.

**Recall with Erase:**

```
 1. load every index on disk; if one fails: error, nothing written
 2. append the RECALL to the main log (fsync); update the state
 3. remove the dead from every index (to the stale lists)
 4. redact the VECTOR records of the erased ids, in every index
 5. redact the main-log records of the erased ids
```

Vectors go before text on purpose. If anything stops between 2 and 5, some text of the erase is still on disk, so the next `Open` finds the erase unfinished (section 7) and finishes it: it loads every index, redacts the vectors of those ids, then the text (`Report.FinishedErase`). With text first, a crash between 4 and 5 would leave vectors of erased text with nothing in the main log to say so.

If at that `Open` an index cannot be loaded or rewritten, `Open` still erases the vectors it can reach, but keeps the text, and the agent opens with the erase still pending: `Report.UnfinishedErase` counts the items, `Report.EraseErr` says why. Erasing the text alone would bring back the problem above. The recall itself stands (the items are dead and never searchable). Dropping or repairing the index, then `Compact` or the next `Open`, finishes the erase.

**Loading an index** replays its log and applies each record:

| VECTOR record | Action |
|---|---|
| target is not a lot or memory in the main log, or its tag does not match that record | the index is `ErrCorrupt` (files from two different times, such as a restored main log) |
| vector not of length 1, or with a NaN or infinity | the index is `ErrCorrupt` (not written by `Embed`) |
| redacted | skipped |
| target alive | searchable; a later vector for the same target replaces it |
| target dead | stale (on disk until Compact) |
| target erased (redacted in the main log) | redacted now |

The last rule finishes any erase that did not reach this index: an index that could not be loaded at the time, or an erase run by a version without indexes.

**Compact** loads every index, redacts every stale record (dead targets and replaced vectors), then compacts the main log as before. Its return value still counts main-log records only.

**DropIndex** closes the index, renames its folder to `.tmp-index-<random>`, forgets it, fsyncs the agent folder and removes it. Dropping is also the way out of a damaged index. The list of indexes changes as soon as a rename succeeds (here and in `CreateIndex`), so a failed fsync after it never leaves an index that is listed but missing, or present but unlisted. A `.tmp-index-` folder that cannot be deleted may still hold vectors, so the next `Open` tries again, and Erase and Compact try again and refuse while it stays.

### Crashes

Inside one index log, section 6 applies unchanged (a torn tail is cut and reported in that index's `Report`). Between the two logs:

| Situation | What happens |
|---|---|
| Crash after a memory is written, before its vector | Nothing to fix: it is not searchable until embedded |
| Crash during an Embed batch | A torn tail in the index log, cut on load; the Embed was never acknowledged |
| Crash after an Untrusted recall | Loading skips the dead targets |
| Crash during an Erase | The next `Open` finishes it, vectors first (above) |
| A write to the index log fails | The index is read again on next use, so records that reached the disk are known (rule 5) |
| Crash during an Erase, and the index is broken at the next `Open` | The agent opens; the erase stays pending, text included (`Report.UnfinishedErase`) |
| Crash during create or drop | A `.tmp-index-` folder, removed when the agent is next opened, or before the next Erase or Compact |
| Index older than the main log (restored alone) | Missing vectors are harmless; dead targets are skipped; vectors of erased ones are erased on load |
| Main log older than the index (restored alone) | Vectors for ids the main log lacks, or whose tag does not match, make the index `ErrCorrupt`; drop it and embed again |

Back up the whole agent folder, index folders included, in one go.

### Costs

- RAM: `dims` bytes per vector plus about 28 bytes of bookkeeping (scale, slack, target, record), plus 4 bytes per main-log id for the target table (768 values: about 0.8 KB per vector, a quarter of float32).
- Disk: about `dims x 4 + 180` bytes per vector.
- The first use of an index replays its whole log, and reads each vector's target record from the main log to check its tag.
- Exact search compares the query with every vector's bytes, then reads a few exact vectors from disk: its time grows with the number of vectors.
- An erase rewrites every index segment that holds an erased vector, as well as the main-log segments.

## 10. Scopes

A scope is a path such as `customers/acme/billing`. Every lot and memory is in one scope, chosen when it is written and never changed; the root scope is `""`. Scopes are optional: an agent that never names one keeps everything in the root.

### Handles limited to a scope

`agent.Scope("customers/acme", "policies")` returns a handle on the same agent that writes into `customers/acme` and sees only it, the scopes below it, and the cited scopes (`policies`), which it may read and use as parents but never write to or recall. Anything else is `ErrUnknownID`, the same answer as for an id that does not exist, so a handle cannot learn what lies outside it. `Search` and `Active` cover only what it sees; `Recall` takes only ids in its own scope and returns only the removed memories it can see (the cascade itself still follows provenance wherever it leads; the tenant rules above keep it inside a tenant). Calls that change the whole agent (`Compact`, `CreateIndex`, `DropIndex`, `CreateScope`, `EraseScope`, `Expire`) need the whole-agent handle (`ErrNeedRoot`). A handle can only narrow. Matching is by whole levels: `acme` does not contain `acme-corp`.

What a scoped handle can and cannot learn:
- **Cited scopes are read only, vectors included.** `Embed` and `EmbedBatch` take only items in the handle's own scope: a cited item's vector is what every other handle searches.
- **A recall says how much it removes elsewhere.** A recall from a plain scope also removes what other plain scopes built on the target alone. `RecallCount` and `WouldRecallCount` return the removed memories the handle sees plus a count of the rest (`RecallResult.Elsewhere`), never their ids, so a preview never says "nothing" when something goes. The MCP preview, `POST /v1/recall/preview` (`elsewhere`) and the command show it, and the MCP confirm code covers it. For a tenant it is always 0.
- **Cite needs a scope.** `Scope("", cite...)` is refused: the root handle sees everything already, so a cite there would look like a limit that does not exist. The HTTP headers `Cheesedb-Scope` and `Cheesedb-Cite` may each appear once (Cite comma-separated), so a proxy that appends a header instead of replacing it cannot let a client pick its own view.
- **Source-type filters count only visible lots**, so filtering by a type cannot reveal the type of a source the handle cannot see.
- **Index vector counts** (`Indexes`) are zero for a scoped handle: they count every scope.
- **Trace and recall causes stay in view.** `Trace` leaves out ancestors outside the view and hides their ids from the legs it shows (counted in `Hidden`), as `Get` does. A cause given with `RecallWith` must be visible to the handle, and `Item.RecalledBecause` is 0 when the cause lies outside the view.
- **What is shared:** ids are numbered across the whole agent, so the ids a handle is given, and `Report().Records`, show how much was written in total, but not where or what. `Item.Hidden` counts parents outside the view. The server's access log records request paths, so `DELETE /v1/scopes/<path>` leaves the erased scope's name in that log.

A scope is a filter the caller chooses, not a permission: whoever holds the agent's token can open the whole agent. Tokens bound to a scope are planned.

### On disk

- Each level of a path is a **SCOPE record** in the agent's main log: its parent and kind in the structural section, its name in the content section. A tenant's name can therefore be erased like any content; the tree stays.
- Lots and memories point to their scope by the SCOPE record's id, in their structural section, together with their expiry.
- A write into a path that does not exist yet adds the missing SCOPE records (as plain scopes) in the same batch, so they land together. Their ids are known in advance because only holders of the ledger's write lock append to the main log.
- No new files: scopes live in the same segments as everything else.

### Kinds and links ("option b")

| A memory in... | may have parents in... |
|---|---|
| a tenant T (or below it) | T or below it, and shared scopes |
| a shared scope | shared scopes only |
| a plain scope (no tenant or shared scope above it) | plain and shared scopes |

- A **tenant** is a sink: nothing outside it may depend on what is inside it, not even the root. So recalling, erasing or expiring anything in a tenant never reaches outside it.
- A **shared** scope can be depended on by anyone; recalling a shared source reaches every tenant that used it, as intended.
- No tenant or shared scope inside another one. A scope's kind is set when it is created (`CreateScope`) and never changes.
- The check runs in `Remember` (`ErrScopeLink`) and again on replay and snapshot load, so a forged log or snapshot is refused.
- The rules start strict on purpose: relaxing them later never invalidates a stored log, tightening them would.

### In memory

- One table, `state.scopes`, keyed by the SCOPE record's id (its parent, kind, tenant and name), plus `state.names` to find a scope from a path. A lot or memory keeps the SCOPE record's id in `node.scope` (4 bytes), so disk and memory use the same number. `node.scope` and `node.expires` (4 bytes, the effective expiry) fit in padding the node already had, so a node is still 64 bytes. A scope created after record 4,294,967,295 is refused; that is far beyond the size an agent is built for.
- **Effective expiry**: a memory lives no longer than its sources. `expires = min(own, max over legs of (min over the leg's parents))`, with 0 meaning never; the same rule as a Fair recall. Parents never change their expiry, so it is computed once, at write and at replay.
- **Search in places.** `Search` can be given scope paths ("places"); it then returns only lots and memories in those scopes or below them. There are no operators or conditions: a place is a path, and that is the whole filter. The ledger builds a yes/no list by record id once per search (`state.inPlaces`); the index skips refused rows before scoring them, in both rounds, so the result is the exact top k among the allowed ones and a small scope searches faster than everything (100k vectors: 17 ms for all, 2.4 ms for a 10% scope, 0.6 ms for a 1% scope). The index itself stores no scopes.
- **Listing scopes.** `Agent.Scopes()` returns each scope that is not erased (path, kind, live lots and memories directly in it), counted in one pass over the nodes; a scoped handle gets only the scopes it sees. `Get` also returns where an item came from, read from its structure (kept by erasure): a memory's legs, a lot's source type. A scoped handle's `Get` leaves out parents it cannot see and counts them in `Item.Hidden`, so a leg never names an id outside its view.
- **Erasing a scope.** `Agent.EraseScope(path)` (whole-agent handle only) writes **one** RECALL record whose target is the scope's SCOPE record, mode Fair, reason Erase; a RECALL of a scope with any other mode or reason, or of a scope already erased, is refused as malformed. Replaying it kills every lot and memory in that scope and below it, in id order, each as by a Fair recall, and marks those scopes dead: `node.dead` on their SCOPE records, and their names leave `state.names` at once, so the path is free and a later write into it creates a new scope. Finding the members is one pass over all nodes; a scope keeps no member list (no RAM per node). Then, as for an Erase recall, the content of every member, of the dead below them, and of the SCOPE records (the names) is erased, vectors first; an interrupted erase is finished by the next `Open` (`pendingErase` treats every member of a dead scope as below an erase target). What stays is the skeleton: ids, legs, scope parents and kinds, `written` and expiry. A record placing a lot, memory or scope inside an erased scope is refused, on replay and in a snapshot. For a tenant nothing outside it is touched; erasing a plain scope reaches, by the Fair rule, what other plain scopes built on it alone.
- **Expiry.** A handle from `Agent.TTL(d)` writes items that expire `d` after they are written (stored as unix seconds). Once that time has passed, reads hide the item at once: `Get` shows it as expired, not alive and without text; `Active` and `Search` leave it out; `Remember` refuses it as a parent. The clock is read only by these live calls, never by replay. `Expire()` then makes it permanent: it recalls (Fair, reason `Expired`, recall reason 3) every item whose **own** expiry has passed, read back from its record rather than taken from the state, so a forged snapshot cannot make it recall live data; memories that expire only through their parents die by that recall's cascade. Content stays until `Compact`. Its RECALL records go to the log in batches of up to 1,000 (one write and fsync each), leaving out items that an earlier one's cascade removes anyway. `Expire` refuses (`ErrClock`) while the clock reads earlier than the newest record's `written` time. `Open` reports such a clock too: `Report.ClockAhead` is how far the newest record is past the clock, when that is more than a minute (the clock was ahead when it was written, or is behind now); until the clock passes it, new records carry that time, since `written` never goes down. The `cheesedb` command prints a note, and `GET /v1/report` shows `clock_ahead_ms`. The `cheesedb` command runs it before every command, `cheesedb serve` at most once a minute per agent; the library never runs it on its own.
- The snapshot stores each node's scope and effective expiry and each scope's parent and kind, but **no scope names**: they are content, and are read back from their SCOPE records when the snapshot is loaded.

## 11. Summaries

A summary is a memory with role 1 (`RoleSummary`), written by `Agent.Summarize(text, sources...)`: one leg holding every source, so recalling any one source removes it. That is on purpose: the summary holds text from that source.

- **Recall cause.** A RECALL record may name a cause: the lot or memory that showed its target was wrong, such as the user's correction (`RecallOptions.Cause`, the MCP `recall` argument `because`, `"because"` on `POST /v1/recall`, `cheesedb recall ... because <id>`). It is a uvarint in the RECALL structure, so it survives every erase and is covered by the chain hash. Live, the cause must be a lot or memory the handle can see, alive and not expired, not the target, and not removed by the recall itself; replay refuses a cause that is not a lot or memory, is the target, is not older than the RECALL, or sits on the erase of a scope. In memory, `state.causes` maps each recalled item to the first RECALL of it that gave a cause (later recalls of a dead item change nothing), only for recalls with a cause, so it stays small; the snapshot stores it. `Get` reports it as `Item.RecalledBecause` (HTTP `recalled_because`), and a scoped handle is not told a cause outside its view. A memory that died only through the cascade has no cause of its own.
- **Outdated.** A RECALL record with reason 4 hides a memory that was right but is no longer current, without killing it: the cause is the newer memory that replaces it, or 0 to retire it (`remember` with `kind` `update` or `duplicate` and `replaces`: MCP, `POST /v1/memories`, `cheesedb remember --kind ... --replaces`, all through `internal/memkind`, which uses only the public API; `update` and `duplicate` are stored the same way, on their own legs only; nothing new on disk). Live, the target must be a live memory the handle may write, not already hidden; the newer memory must be alive, visible, not hidden itself (so no loops), and something the target's scope may depend on (a memory in a tenant cannot hide one outside it); the mode must be Fair. Nothing cascades: the hidden memory stays alive for its children and readable through `Get` and `Trace` (`Item.OutdatedRecord`, `Item.OutdatedBy`), and leaves `Active`, `ActiveWhere` and `Search` while its replacement is alive. If the replacement dies, it shows again with no record. A Fair untrusted recall whose target is the outdated RECALL record undoes it. In memory, `state.outdated` maps each hidden memory to its RECALL record and replacement, only for hidden ones, so it stays small; the snapshot stores it. Replay refuses an outdated recall of a lot, a non-Fair one, and an undo of anything but a current outdated record.
- **Role byte.** One byte in the MEMORY structure, kept forever and covered by the chain hash: 0 = memory, 1 = summary. Other values are free for later roles without a layout change; a value this version does not know is refused as malformed. It says what a memory *is*; whether it is alive comes from recalls and the clock, as before. In memory it is `node.role`, in padding the node already had (still 64 bytes); the snapshot stores it per memory.
- **Rewriting.** After a recall, `Agent.Rewritable(recalled, removed)` lists the summaries among the removed that still have live sources the handle can see (the recalled id itself is left out). The old summary stays dead; recall is permanent. **cheesedb never writes the new summary and never calls a model for it.** It only reports: the MCP `recall` reply tells the model which sources are left and to store a new summary with `remember`, `kind: "summary"`; `POST /v1/recall` answers a `rewrite` list (`{"summary", "sources"}`); `cheesedb recall` prints the `cheesedb remember --kind summary` line to run.
- **No link from new to old.** The new summary is an ordinary write with its own legs; nothing records that it replaces the old one. So the list is only known at recall time: a later call cannot tell which summaries were already rewritten.


## 12. Filters

`Agent.ActiveWhere(f)` and `Agent.SearchWhere(index, q, k, f)` take a `Filter` of four plain fields; each one that is set must match, and there are no operators (a model fills in fields, not a query). They combine with the handle's scope, and expired items stay hidden. Search with a filter is still the exact top k among what matches: the filter is the same yes/no list by record id that scopes use (`keep`, in `internal/ledger/filter.go`), skipped in both rounds of the index search.

| Field | Keeps | How, and what it costs |
|---|---|---|
| `Since`, `Until` | what was written at or after `Since`, before `Until` | `written` never goes down along the log, so a time range is an id range: two binary searches over the records on disk (about 20 reads each at 1M records). No write time is kept in memory. A memory's time is when it was remembered. |
| `SourceType` | lots of that source type, and memories with one in their ancestry (through any leg) | One pass in id order (parents come first). Source types live only in the LOT records, so the first such filter reads every lot once and caches its type as a 2-byte number by record id (`Ledger.types`, in RAM, gone on close); later calls read only lots added since. An agent that never filters by source type pays nothing. |
| `From` | that lot or memory and everything below it (through any leg) | A walk down the child links, as for a recall. Must be an item the handle can see (`ErrUnknownID`). |

Entry points: MCP `list_memories` and `search` take `since`, `until`, `source_type` and `from`; `GET /v1/memories?since=7d&source_type=email&from=12` and the same fields in the body of `POST /v1/indexes/{name}/search`; the command's `--since`, `--until`, `--type` and `--from` on `active`, `search` and `ask`. Times are read by `ParseWhen`: an age (`7d`, `12h`), a date (`2025-06-01`, UTC) or RFC 3339.
