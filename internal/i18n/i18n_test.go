package i18n

import (
	"strings"
	"testing"

	"github.com/wir-drei-digital/files/internal/errs"
)

// TestKindsAreComplete: every kind and every reason has a sentence in both
// languages.
func TestKindsAreComplete(t *testing.T) {
	for _, k := range errs.Kinds {
		if !Has(ErrorKey(k, "")) {
			t.Errorf("kind %s has no message in both languages", k)
		}
		for _, r := range errs.Reasons[k] {
			if !Has(ErrorKey(k, r)) {
				t.Errorf("reason %s.%s has no message in both languages", k, r)
			}
		}
	}
	for r := range errs.Reasons {
		found := false
		for _, k := range errs.Kinds {
			found = found || k == r
		}
		if !found {
			t.Errorf("reasons for unknown kind %s", r)
		}
	}
}

func TestVoice(t *testing.T) {
	for key, m := range catalog {
		for lang, s := range m {
			if strings.ContainsAny(s, "—–") {
				t.Errorf("%s/%s has a dash: %q", key, lang, s)
			}
			if lang == DE && strings.Contains(s, "ß") {
				t.Errorf("%s/de uses ß: %q", key, s)
			}
			if lang == DE && (strings.Contains(s, " Sie ") || strings.Contains(s, " Ihr")) {
				t.Errorf("%s/de not in du-form: %q", key, s)
			}
		}
	}
}
