package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func FuzzDecodeCursor(f *testing.F) {
	key := argsKey(toolGet, map[string]any{"kind": "pods"})
	f.Add(encodeCursor(cursor{Offset: 3, Key: key}))
	f.Add(encodeCursor(cursor{Offset: -1, Key: key}))
	f.Add(encodeCursor(cursor{Offset: maxOffset + 1, Key: key}))
	f.Add("")
	f.Add("!!!")
	f.Add("eyJvIjoxfQ")
	f.Fuzz(func(t *testing.T, s string) {
		off, err := decodeCursor(s, key)
		if err != nil {
			return
		}
		if off < 0 || off > maxOffset {
			t.Fatalf("decodeCursor(%q) = %d, out of range", s, off)
		}
		if s != "" {
			if back, err := decodeCursor(encodeCursor(cursor{Offset: off, Key: key}), key); err != nil || back != off {
				t.Fatalf("round trip of %d: %d, %v", off, back, err)
			}
		}
	})
}

// FuzzToolArguments sends arbitrary arguments to every tool through the
// SDK, as a client would. Whatever arrives, the server must answer with a
// result or a tool error, never panic or hang. The only context refuses
// connections at once, so calls that pass validation stay fast.
func FuzzToolArguments(f *testing.F) {
	tools := []string{toolContexts, toolStatus, toolProblems, toolVersions, toolReport, toolGet, toolLogs}
	for i, seed := range []string{
		`{}`, `{"contexts":["^prod-"],"exclude":"dev"}`, `{"contexts":"x"}`, `{"contexts":[1]}`,
		`{"check":true}`, `{"since":"1h","problemsOnly":true}`, `{"since":"-5m"}`,
		`{"pendingFor":"10m","expectVersion":"1.30"}`, `{"expectVersion":"v1.x"}`,
		`{"kind":"pods","allNamespaces":true,"labelSelector":"app in (a,b)","limit":5}`,
		`{"kind":"secrets"}`, `{"kind":"pods","fieldSelector":"status.phase!=Running"}`,
		`{"kind":"pods","labelSelector":"!!"}`, `{"cursor":"AAAA"}`, `[]`, `null`, `"x"`, `{"limit":1e99}`,
		`{"pod":"api","previous":true,"tailLines":10}`, `{"labelSelector":"app=x","since":"1h","maxPods":20}`, `{"pod":"a","follow":true}`,
	} {
		f.Add(uint8(i), []byte(seed))
	}

	path := filepath.Join(f.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(fixtureKubeconfigUnreachable), 0o600); err != nil {
		f.Fatal(err)
	}
	fm := testMCP(f, path)
	fm.clusterTimeout = time.Second
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := newFleetMCPServer(fm).Connect(ctx, st, nil)
	if err != nil {
		f.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fuzz"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})

	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if !json.Valid(raw) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tool := tools[int(which)%len(tools)]
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(raw)})
		if ctx.Err() != nil {
			t.Fatalf("%s %s: no answer within 10s", tool, raw)
		}
		if err == nil && res == nil {
			t.Fatalf("%s %s: nil result without an error", tool, raw)
		}
	})
}
