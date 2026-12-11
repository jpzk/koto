package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// providerModelSeen emulates a case-sensitive, last-duplicate-wins JSON
// parser: the model a provider would serve and bill.
func providerModelSeen(body []byte) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return "?"
	}
	s, _ := m["model"].(string)
	return s
}

// Under a USD cap the guest must not be able to spend past it by choosing a
// model name koto does not price, or one koto parses differently from the
// provider. Cap $0.50/day, priced $10/Mtok, 100k prompt tokens per response:
// the first request costs $1 and every later one must be refused.
func TestBudgetUSDCapChargesUnpricedModels(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"case-dup-key", `{"model":"llama-3.3-70b","MODEL":"x","messages":[]}`},
		{"dup-key", `{"model":"x","model":"llama-3.3-70b","messages":[]}`},
		{"unpriced-model", `{"model":"qwen3-235b","messages":[]}`},
		{"case-folded-model", `{"model":"LLAMA-3.3-70B","messages":[]}`},
		{"priced-model", `{"model":"llama-3.3-70b","messages":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = claudeCapsEnv(t, providerVenice)
			capsTestEnv(t)
			if err := os.WriteFile(veniceKeyPath(), []byte("venice-test-key\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var served []string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				served = append(served, providerModelSeen(b))
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"x","choices":[],"usage":{"prompt_tokens":100000,"completion_tokens":0}}`)
			}))
			t.Cleanup(up.Close)
			veniceUpstream = up.URL
			kV := budgetKey{providerVenice, budgetAuthAPIKey}
			saveCaps(t, &budgetConfig{
				Prices: map[string]map[string]budgetPrice{providerVenice: {"llama-3.3-70b": {In: fp(10), Out: fp(10)}}},
				Caps:   map[string]budgetCaps{kV.String(): {USDPerDay: 0.5}},
			})
			ok := 0
			for i := 0; i < 5; i++ {
				r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer proxied")
				rec := httptest.NewRecorder()
				(&handler{group: "tg"}).ServeHTTP(rec, r)
				if rec.Code == 200 {
					ok++
				}
			}
			tot := budgetSpendTotalsFor(kV)
			t.Logf("relayed %d/5; provider served %v; recorded DayUSD=$%.2f DayTok=%d", ok, served, tot.DayUSD, tot.DayTok)
			if ok != 1 {
				t.Errorf("relayed %d requests past a $0.50/day cap, want 1 (the one that crosses it)", ok)
			}
			if tot.DayUSD < 1 {
				t.Errorf("recorded DayUSD=$%.2f for 100k tokens, want >= $1.00 (highest known price)", tot.DayUSD)
			}
		})
	}
}

// A priced model with an unpriced token type must not add $0 under a cap.
func TestBudgetUSDCapFillsUnpricedTokenTypes(t *testing.T) {
	capsTestEnv(t)
	k := budgetKey{providerVenice, budgetAuthAPIKey}
	cfg := &budgetConfig{
		Prices: map[string]map[string]budgetPrice{providerVenice: {
			"a": {In: fp(1)},
			"b": {In: fp(2), CacheRead: fp(4)},
		}},
		Caps: map[string]budgetCaps{k.String(): {USDPerMonth: 100}},
	}
	d := budgetRecordSpend(k, "a", map[string]any{"input_tokens": 1e6, "cache_read_input_tokens": 1e6, "output_tokens": 1e6}, cfg)
	// in: own price 1; cache_read: provider max 4; out: no price anywhere, provider max of any type 4.
	if !d.Priced || d.USD != 9 {
		t.Fatalf("delta = %+v, want priced $9", d)
	}
	// Without a USD cap nothing is invented: the request stays unpriced.
	cfg.Caps = nil
	if d := budgetRecordSpend(k, "a", map[string]any{"input_tokens": 1e6, "output_tokens": 1e6}, cfg); d.Priced {
		t.Fatalf("uncapped delta = %+v, want unpriced", d)
	}
}

// A USD cap with nothing priced for the provider cannot be enforced: refuse.
func TestBudgetUSDCapWithoutPricesFailsClosed(t *testing.T) {
	capsTestEnv(t)
	k := budgetKey{providerVenice, budgetAuthAPIKey}
	cfg := &budgetConfig{Caps: map[string]budgetCaps{k.String(): {USDPerDay: 1}}}
	if ref := budgetEvalCaps(k, cfg); ref == nil || ref.Kind != budgetCapConfigFail {
		t.Fatalf("refusal = %+v, want %q", ref, budgetCapConfigFail)
	}
}

// The model name koto prices must be the one a case-sensitive provider
// parser serves; anything ambiguous is "other" (never priced).
func TestBudgetModelFromBodyStrict(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"gpt-5"}`:                        "gpt-5",
		`{"messages":[{"model":"x"}],"model":"a"}`: "a",
		`{"model":"a"}`:                            "a",
		`{"model":"a","MODEL":"b"}`:                budgetModelOther,
		`{"Model":"a"}`:                            budgetModelOther,
		`{"model":"a","model":"b"}`:                budgetModelOther,
		`{"model":"GPT-5"}`:                        budgetModelOther,
		`{"model":" gpt-5"}`:                       budgetModelOther,
		`{"model":7}`:                              budgetModelUnknown,
		`{"model":"a"} {"model":"b"}`:              budgetModelUnknown,
		`{"model":""}`:                             budgetModelUnknown,
		`[]`:                                       budgetModelUnknown,
		``:                                         budgetModelUnknown,
		`{"x":1}`:                                  budgetModelUnknown,
	} {
		if got := budgetModelFromBody([]byte(body)); got != want {
			t.Errorf("budgetModelFromBody(%s) = %q, want %q", body, got, want)
		}
	}
	if providerModelSeen([]byte(`{"model":"a","MODEL":"b"}`)) != "a" {
		t.Fatal("provider emulation broken")
	}
}
