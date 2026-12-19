// Package private creates files and folders that only the current OS user
// can open: the store, the home folder, agent tokens, the admin key and
// the TLS key.
//
// On macOS, Linux and the BSDs that is file mode 0600 for files and 0700
// for folders. Windows ignores those modes (a file gets whatever its
// folder lets in), so there the same functions set an access list that
// allows this user only, and no one else. A folder's list is inherited by
// everything later created inside it.
package private
