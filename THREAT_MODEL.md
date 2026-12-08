# cheesedb threat model

Who cheesedb trusts, who it defends against, and what it explicitly does not protect. Written for v1. Each later version adds a column, not a rewrite.

## What is being protected

1. **Integrity of each agent's memory.**
   - Memories follow their sources: no memory survives recall of what it depended on.
   - No memory is built on a recalled source.
   - The history is not edited silently.
2. **Separation between agents.** One agent's handle cannot read or change another agent's data.
3. **Erasure on request** (`Recall(..., Erase)`). The content of the recalled source and of every dead memory below it is removed from the live files before `Recall` returns, and so are their vectors in every index: a vector can be turned back into an approximation of its text, so it is treated as content. `Compact()` does the same for other dead records and their vectors.

## Who is trusted

| | v1 (embedded library, now) | v2 (memory server, planned) |
|---|---|---|
| **Host program** (the code that calls `cheesedb.Open`) | Fully trusted: it holds every token it creates, and it can read the store folder | Not trusted with other agents' data: it talks to the server over a Unix socket with its own token |
| **OS user running the host** | Fully trusted: owns the folder (0700) and files (0600) | The server runs as its own OS user; hosts cannot read its files |
| **OS root / machine admin** | Trusted (cannot be defended against) | Trusted for availability; the external witness detects their history rewrites |
| **Disk and file system** | Trusted to keep what fsync acknowledged. Accidental damage is detected (crc, digest, chain), not repaired | Same |
| **External witness** | None. The caller may keep `Verify()`'s head fingerprint elsewhere by hand | Receives signed head checkpoints; detects rewrites and truncation |

## Attackers in v1

| Attacker | Can | Cannot |
|---|---|---|
| **Prompt-injected LLM** using a tool built on cheesedb | Write false memories through that agent's handle, if the tool allows it. Recall that agent's memories. | Reach another agent: no method takes an agent name or id, so there is no parameter to inject. Build a memory on a recalled source. Undo a recall. |
| **Buggy tool or plugin** with one agent's handle | The same as the LLM above, by mistake | The same as above |
| **Another agent's code** (holding only its own token) | Everything to its own agent | Open another agent: tokens are 32 random bytes, and the store keeps only their SHA-256, so the files do not reveal tokens. A name is not a token. |
| **Someone who reads the store folder** (backup, stolen disk, same OS user) | Read every memory's content (not encrypted in v1). Read the agent names (hex is an encoding, not encryption). | Learn any token. Learn erased content from the current files: the content is gone, and its salted digest reveals nothing. (Older copies of the files may still hold it.) |
| **Someone who writes the store folder** (same OS user, root, compromised host) | Corrupt or delete anything. Redact records. Rewrite the history if they recompute every hash after their change; remove the newest records. Edit a record in the middle of a segment that `state.snap` covers, keeping its size, and have `Open` load the agent anyway (it does not re-read those records). Edit `state.snap` itself and recompute its crc, so the agent opens with a wrong state. | Do it unnoticed if a head fingerprint was kept elsewhere and is compared later. Edit any record in the middle without rebuilding the chain and pass `Verify`, which re-reads every record. |
| **A crash or power loss** | Lose writes that were never acknowledged | Lose acknowledged writes. Leave a half-written record, seal or agent folder that `Open` does not detect and handle. |

## The local MCP server (`cheesedb mcp`, v1)

An MCP app (Claude Code, Cursor, ...) starts `cheesedb mcp <agent>` and sends it JSON-RPC over standard input and output. There is no network listener. The agent is named on the command line, and its token is read from the user's token folder when the server starts.

| | Trusted? |
|---|---|
| **The MCP app** (it starts the server and relays the model's calls) | Yes, like any host program: it is configured by the user and runs as the user |
| **The model** (everything it says and every tool call it makes) | **No.** It may be prompt-injected by any page, message or tool result it has read |

What a model can do through the tools (six, and `search` when an embedding model is set up):
- Add lots and memories, with whatever source types and legs it chooses. Legs are declared by the model, so a wrong or malicious declaration is stored as written.
- Recall any lot or memory of its agent. Recall erases the text from disk unless the model passes `erase: false`, so an injected recall can destroy the memories built on a source, permanently. Recall takes two calls: the first only previews what would be removed and returns a confirm code (keyed to this server process and to the exact list, so it goes stale if anything changes). When the app supports MCP elicitation, the second call asks the person in a form the model cannot fill in, and nothing is removed without their yes. Without elicitation, the two calls only make the model look first: an injected model can make both. Recall itself is accepted: it is how a model removes a wrong or poisoned source, and the server cannot tell a correct recall from an injected one. In apps without elicitation, the app's own tool approval is the person's only check.
- Read live lots and memories (`get`, `list_memories`, `search`), and the structure of any of its own (`trace`: legs, status and source types, but no recalled text). Search returns only memories alive at that moment.
- Send text to the embedding server, if one is set up: every `remember` sends the memory's text and every `search` its question. The server is chosen by the user and trusted like the LLM itself; a hosted one keeps copies that an `Erase` cannot reach.

- Say why it recalled something (`because`: the id of the correction). The cause is kept in the RECALL record's structure for good, erase included, so "3 was removed because of 12" stays readable even after both texts are gone; a model can name a misleading cause, as it can declare misleading legs.

What it cannot do through the tools:
- Reach another agent: no tool takes an agent name or id.
- Read the text of a recalled item. `get` and `trace` withhold it even when the text is still on disk (recalled with `erase: false`, or by a Go program with `Untrusted`), so a recalled injection is not handed back to the model.
- Undo a recall, or build a memory on a recalled parent.
- Crash the server with a malformed, unknown or oversized message: those get an error answer and the session goes on.

**What it cannot stop: a model that can also run shell commands.** Claude Code and Cursor can run commands as the user. Such a model can skip the tools and run `cheesedb show bob`, read the tokens in the token folder, or read the segment files directly. The agent name on the command line does not prevent this, and putting the token in an environment variable would only move it into the app's settings file, which the same model can read. Isolation over MCP therefore holds only when the tools are the model's only way to the data. Partial mitigations are the app's permission deny rules and its sandbox (neither is a hard boundary). Real separation needs the data owned by another OS user, which is the planned v2 memory server.

## MCP over HTTP (`cheesedb serve --mcp`)

The same tools, served by the memory server at `/mcp` to apps that connect to a URL. It is off unless the operator passes `--mcp`. Everything said above about the model holds, with these differences:

- **The agent is chosen by the token** in the `Authorization` header, as for `/v1`. `/mcp` runs behind the same checks as every `/v1` route (TLS for any address but this machine, the token, refusing requests from web pages by `Origin` and `Host`, the request and per-agent limits, a 2 MiB body cap), so it can do nothing the same token cannot already do through `/v1`.
- **No elicitation.** One request gets one answer, so the server cannot ask the person. A recall relies on its preview, its confirm code and the app's own tool approval. The confirm code's key is random per server process.
- **A recall never removes more than its preview showed.** Other requests on the same agent can write between a preview and the confirmed recall. The recall is checked and done under the agent's write lock (`Agent.RecallWith` with `RecallOptions.Expect`); if it would now remove anything else, it removes nothing and the model gets a fresh preview.
- **No sessions.** No session id is issued or accepted, so there is none to steal or guess.
- **No model on the server.** There is no `search` tool and no vectors are made: the server never calls an embedding model, holds no model key and makes no outbound calls.
- **Server failures are not shown to the model.** A tool that fails because of a file or a damaged log answers "internal error"; the details go to the server's log with file paths removed, since paths name the store folder and, in hex, the agent.
- **The token sits in the app's settings**, readable by anyone, or any model with a shell, who can read that file. This is the same as for any `/v1` client.
- **Recalled text stays withheld over HTTP too.** `GET /v1/items/{id}` does not return the text of a recalled item, even while it is still on disk (recalled as untrusted and not yet compacted); it answers `withheld: true`. The text is still in the files until `Compact`, so anyone with file access can read it, as before.

## Explicitly not protected (v1)

- **Confidentiality at rest.** Content is stored unencrypted. A `keyID` field is reserved for per-agent encryption.
- **The host program.** It can read every agent. Isolation by token protects agents from tools and from each other, not from the program that owns the store.
- **Scopes against a token holder.** A handle limited to a scope (`Agent.Scope`) is a filter the program chooses. It keeps a tool or a model that only gets that handle away from other scopes, but anyone with the agent's token can open the whole agent. Tokens bound to a scope are not built. Over MCP, `cheesedb --scope <path> mcp <agent>` gives the model only that scope, and no tool takes a scope; a model with a shell can still run cheesedb without `--scope` (see the MCP section).
- **Deliberate history rewrites by someone with write access,** unless the caller keeps head fingerprints elsewhere. v2: signatures and a witness.
- **Edits that only `Verify` sees.** Since snapshots, `Open` re-reads only the records after the snapshot, plus each covered segment's size, seal, and first and last record. An edit or damage elsewhere in a covered segment that keeps its size is not seen at `Open`; reading that record, or `Verify`, finds it. The snapshot has only a crc, so whoever can write the folder can also give `Open` a wrong state (it is checked against the log's shape, not record by record). Run `Verify` to check a store you did not watch. `Verify` checks the log, not the state built from the snapshot: a snapshot forged with a matching crc (items marked dead, moved to other scopes, given other expiries) is not seen by it. Deleting `state.snap` makes the next open rebuild everything from the log.
- **Secure deletion.** `DeleteAgent` and redaction remove files and content. Backups, snapshots and SSD blocks may keep copies.
- **Two processes on one store, where the lock cannot work.** The file lock is advisory: it stops a second cheesedb, not a program that ignores it. It may not work on network file systems, and some systems (Solaris, AIX) have none.
- **Denial of service.** An agent can fill the disk, or make its own log slow to replay. Quotas are not built.
- **Search results against someone with write access.** Editing an index's files can change which ids a search returns (not what a memory says: the text always comes from the main log). The index has its own hash chain, with the same limits as the main one; keep `VerifyIndex`'s head elsewhere to detect a rebuilt chain. Each vector carries a tag from its memory's chain hash, which catches an index and a main log from different histories (a main log restored alone); it is a consistency check, not a defence against someone who rewrites both.
- **What erasure keeps.** `Erase`, `Compact` and `EraseScope` remove text, vectors and scope names, not structure: ids, legs, source types, scope parents and kinds, expiries, write times and recall causes stay, and `trace` shows them. Someone who can read the log learns that something existed, when, what it was built on and why it was removed, but not what it said.
- **Truth of the legs.** Callers declare legs. cheesedb cascades over what is declared, not over what an agent "really" read. Over MCP the caller is the model, so a prompt-injected model can declare them wrongly. (v2: recording reads per session as default legs.)
- **A model with a shell over MCP.** See [the MCP section](#the-local-mcp-server-cheesedb-mcp-v1).
- **Code execution by agents.** cheesedb stores data; it does not run agents or tools. Agents that execute code need a sandbox per agent (for example wazero, or a process per agent). That is the host's job.

## Mechanisms and what each one is for

| Mechanism | Defends against |
|---|---|
| Token per agent; only SHA-256(token) stored; no method takes an agent name | One agent, tool or injected prompt reaching another agent |
| Hex-encoded folder names; 1-127 byte names | Path tricks (`../x`, `a/b`) and case-insensitive name collisions |
| Folder 0700, files 0600 | Other OS users reading or changing the store |
| CRC-32C per record and per seal | Accidental damage: torn writes, flipped bits |
| Salted content digest | A content edit that keeps the crc valid. After redaction, guessing the erased content. |
| Hash chain checked by `Verify` and by a full replay at `Open` (from a snapshot: only the records after it) | Editing, removing, inserting or reordering records in the middle of the history |
| Snapshot checks at `Open`: crc, a state replay could build, each covered segment's size and seal, its first and last record's chain hash | A damaged snapshot, one from another agent or history, or one older or newer than the log, being used: any mismatch means a full replay |
| Head fingerprint from `Verify` | Rebuilt chains and removed newest records, when a copy is kept elsewhere |
| Seal files | Damage to, or tampering with, sealed segments; a sealed segment being removed |
| Write lock per agent; one ledger per agent in a store | Two writers on one agent's files inside one process |
| File lock on the store folder (`LOCK`), taken first in `cheesedb.Open` | A second process (or a second `Open`) writing the same files, or deleting another process's half-created agent |
| MCP tools: no tool takes an agent; strict argument decoding; `recall` erases by default, after a preview with a confirm code and, where the app supports elicitation, the person's yes; `get` withholds recalled text; one bounded line per message | A model recalling in one careless call, or (with elicitation) without the person's consent; a model reaching another agent through a parameter; a recalled injection being read back; a broken or oversized message ending the session |
| Redaction (`Erase`, `Compact`): segment rewritten without the content, atomic rename, finished on `Open` after a crash | Erased content remaining in the live files |
| Recall with `Expect` (`RecallWith`; the MCP recall tool, `POST /v1/recall` with `expect`): the removal checked against the preview under the write lock | A memory written by another app or request between a preview and the confirmed recall being erased without anyone seeing it |
| Recalled text withheld by the MCP `get` and `trace` and by `GET /v1/items/{id}` | A recalled injection or private text being read back through the tools or the API while it is still on disk |
| `/mcp` added through the server's own route checks (`AgentRoutes`): token, scope headers, Origin and Host, limits, 2 MiB body; no sessions; no model on the server; server failures answered as "internal error" | MCP over HTTP being a weaker way in than `/v1`; file paths (which name the agent) reaching a client |
| Scope filter on `Get`, `Trace` and recall causes | A scoped handle learning ids, parents or causes outside its view |
| `cuts` file written and fsynced before a torn tail is cut; `Report.Cuts` on every open; `cheesedb verify` fails; `list_memories` and `search` warn the model | A cut (a crash, or an edit made to look like one) being reported once and then forgotten |
| Vector indexes: dead items removed from memory at once; vectors erased before text, finished on `Open` or on the next load of the index (or left pending, text included, while an index is broken); Erase and Compact refused while an index cannot be loaded or a dropped one deleted | A recalled memory found again by search; erased text surviving as its vector |

## Before any real-world use

An external security review (on the roadmap).
