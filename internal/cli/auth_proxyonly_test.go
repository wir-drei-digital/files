//go:build proxyonly

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProxyOnlyBuildCannotSignIn(t *testing.T) {
	e := anyEnv(t)
	cfg := filepath.Join(e.home, "accounts.json")
	os.WriteFile(cfg, []byte(`{"accounts":{"nc":{"backend":"nextcloud","server":"https://cloud.example.ch","copies":"`+filepath.ToSlash(filepath.Join(e.home, "nc"))+`"}}}`), 0o600)
	e.vars["FILES_CONFIG"] = cfg
	for _, args := range [][]string{{"auth", "login"}, {"auth", "logout"}, {"init"}} {
		o := e.run(args...)
		if o.code != 2 || !strings.Contains(o.stderr, `"proxyonly_build"`) {
			t.Fatalf("%v: %+v", args, o)
		}
	}
	o := e.run("auth", "status", "--json")
	if o.code != 0 || !strings.Contains(o.stdout, `"connection":"connected"`) {
		t.Fatalf("%+v", o)
	}
}
