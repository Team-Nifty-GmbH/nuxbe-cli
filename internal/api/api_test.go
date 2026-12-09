package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListToolsKeepsSchemasAcrossPages(t *testing.T) {
	pages := map[string]string{
		"":  `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a","inputSchema":{"type":"object","properties":{"long_property_name":{"type":"string"}}}}],"nextCursor":"2"}}`,
		"2": `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"b","inputSchema":{"type":"object"}}]}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(pages[req.Params.Cursor]))
	}))
	defer srv.Close()

	tools, err := New(srv.URL, "t", "test").ListTools(context.Background(), "/nuxbe-mcp")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 {
		t.Fatalf("got %d tools", len(tools))
	}
	for _, tl := range tools {
		if !json.Valid(tl.InputSchema) {
			t.Fatalf("%s: corrupted schema %s", tl.Name, tl.InputSchema)
		}
	}
	if string(tools[0].InputSchema) != `{"type":"object","properties":{"long_property_name":{"type":"string"}}}` {
		t.Fatalf("first page schema changed: %s", tools[0].InputSchema)
	}
}
