package runner_test

import (
	"path/filepath"
	"strings"
	"testing"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestReview(t *testing.T) {
	for _, tc := range []struct{ name, impact string }{
		{"independent", "independent"}, {"same", "conflict"}, {"rule", "conflict"}, {"unknown", "unknown"}, {"before_write", "independent"}, {"late_rule", "independent"}, {"other_tree", "unknown"}, {"intent", "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := repo(t)
			file := filepath.Join(dir, "labels.json")
			rule := filepath.Join(dir, "rules.json")
			put(t, rule, `{"login":"Sign in"}`)
			prior := strings.Replace(initial, "original", "earlier", 1)
			put(t, file, prior)
			w, b, _ := workerAt(t, dir, store.Location{Dir: filepath.Join(t.TempDir(), "state")}, "rules.json")
			base, e := b.Baseline(ctx)
			if e != nil {
				t.Fatal(e)
			}
			intent := b.Ref().Target
			manual := strings.ReplaceAll(strings.Replace(prior, "earlier", "human", 1), "\n", "\r\n")
			switch tc.name {
			case "same":
				manual = strings.Replace(manual, "Sing in", "custom", 1)
			case "rule":
				put(t, rule, `{"login":"Disable"}`)
			case "unknown":
				put(t, rule, "?")
			case "other_tree":
				_, other := worker(t, repo(t))
				base, e = other.Baseline(ctx)
				if e != nil {
					t.Fatal(e)
				}
			case "intent":
				intent = "different"
			}
			put(t, file, manual)
			r := b.Review(ctx, "p", base, intent, []runner.Proof{{Ref: "old", Baseline: base, Target: b.Ref().Target}})
			if r.Impact != tc.impact || r.CurrentRef == "" || len(r.History) != 1 || len(r.ProofRefs) != 0 {
				t.Error(r)
			}
			if tc.name == "before_write" {
				manual += " "
				put(t, file, manual)
			}
			if tc.name == "late_rule" {
				put(t, rule, `{"login":"Disabled"}`)
			}
			_, e = w.Tool(ctx, b, "edit", protocol.Edit, r.Version, goal.Want)
			want := manual
			if tc.name == "independent" {
				if e != nil {
					t.Fatal(e)
				}
				want = strings.Replace(manual, "Sing in", "Sign in", 1)
			} else if e == nil {
				t.Error("争议写入未被挡住")
			}
			if got := contents(t, file); got != want {
				t.Fatalf("人工版本被覆盖 %q", got)
			}
		})
	}
}
