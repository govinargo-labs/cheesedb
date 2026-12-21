package main

// A plug for any guard model. Unlike guard.go, which speaks llama-server
// with one particular model, this client speaks a small HTTP contract that
// any program can answer, so a user can attach whatever model they like
// behind a few lines of glue.
//
// Setting, in <home>/llm.conf or the environment (which wins):
//
//	guard_url   GUARD_URL   where to POST; loopback only: every checked text
//	                        is sent there
//
// The contract: cheesedb sends   POST <guard_url>
//
//	{"text": "the text to check"}
//
// and the guard answers 200 with
//
//	{"injection": true}     the text tries to instruct an AI
//	{"injection": false}    it does not
//
// Other fields in the answer (a score, a label) are ignored. Anything else,
// a missing "injection" included, is an error, and an error refuses the
// text: with a guard set up, nothing is stored unchecked.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// maxPlugAnswer is the most of an answer that is read; a real one is a
// few bytes.
const maxPlugAnswer = 64 << 10

type httpGuard struct {
	url    string
	client *http.Client
}

// guardSetting returns a guard setting: the environment first, then
// llm.conf.
func guardSetting(name string) (string, error) {
	if v := os.Getenv(llmSettings[name]); v != "" {
		return v, nil
	}
	conf, err := readConf(filepath.Join(homeDir, "llm.conf"))
	if err != nil {
		return "", err
	}
	return conf[name], nil
}

// newHTTPGuard reads the setting. It returns nil, and no error, when
// guard_url is not set.
func newHTTPGuard() (*httpGuard, error) {
	u, err := guardSetting("guard_url")
	if err != nil || u == "" {
		return nil, err
	}
	if err := loopbackOnly(u); err != nil {
		return nil, fmt.Errorf("guard_url %s: %v", u, err)
	}
	return &httpGuard{url: numericLoopback(u), client: guardClient()}, nil
}

// Check sends text to the guard. It is tools.Host.Guard.
func (g *httpGuard) Check(text string) (injection bool, err error) {
	body, err := json.Marshal(struct {
		Text string `json:"text"`
	}{text})
	if err != nil {
		return false, err
	}
	resp, err := g.client.Post(g.url, "application/json", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxPlugAnswer))
	if err != nil {
		return false, err
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("guard_url answered %s, want 200", resp.Status)
	}
	var out struct {
		Injection *bool `json:"injection"`
	}
	if err := json.Unmarshal(answer, &out); err != nil || out.Injection == nil {
		return false, errors.New(`guard_url answered something else than {"injection": true} or {"injection": false}: ` +
			strings.TrimSpace(excerptBytes(answer, 80)))
	}
	return *out.Injection, nil
}

// excerptBytes is the start of b for an error message.
func excerptBytes(b []byte, n int) string {
	if len(b) > n {
		return strings.ToValidUTF8(string(b[:n]), "") + "..."
	}
	return string(b)
}
