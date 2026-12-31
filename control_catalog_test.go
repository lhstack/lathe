package main

import (
	"encoding/json"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestPersonalCatalogProvider(t *testing.T) {
	a, st := newTestApp(t)
	catalog := controlCatalog{a}
	p := store.Provider{Name: "本地测试", BaseURL: "http://127.0.0.1:1", Protocol: config.ProtocolOpenAIChat}
	if _, err := catalog.AddControlProvider(p); err == nil {
		t.Fatal("accepted missing key")
	}
	p.APIKey = "local-test-provider-private"
	id, err := catalog.AddControlProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := st.GetProvider(t.Context(), id)
	if err != nil || actual.APIKey != p.APIKey {
		t.Fatal("provider credential not stored")
	}
	raw, err := json.Marshal(actual)
	if err != nil || strings.Contains(string(raw), p.APIKey) {
		t.Fatal("serialized provider key")
	}
	if err := catalog.UpdateProviderWithOptions(id, "更新", p.BaseURL, "", p.Protocol, p.Responses); err != nil {
		t.Fatal(err)
	}
	actual, err = st.GetProvider(t.Context(), id)
	if err != nil || actual.APIKey != p.APIKey || actual.Name != "更新" {
		t.Fatal("provider edit changed key")
	}
}
