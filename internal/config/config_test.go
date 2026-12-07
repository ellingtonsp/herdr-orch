package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nope.toml")
	c, err := LoadFile(p)
	if err != nil || c.Found || c.File != p {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestExample(t *testing.T) {
	c, err := LoadFile("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Found || c.Owner.Principal != "you" || c.DefaultProject != "myapp" {
		t.Fatalf("%+v", c)
	}
	if a := c.Agents["review"]; a.Kind != "codex" || a.Model != "" || a.Effort != "high" {
		t.Fatalf("review agent %+v", a)
	}
	if c.Agents["build"].Model != "claude-sonnet-5-5" || len(c.Agents) != 5 {
		t.Fatalf("agents %+v", c.Agents)
	}
	if c.Slots != (Slots{Local: 3, IOS: 1, MinFreeRAMPct: 30}) {
		t.Fatalf("slots %+v", c.Slots)
	}
	l := c.Integrations.Linear
	if l.Team != "ENG" || l.APIKeyEnv != "LINEAR_API_KEY" || l.KeychainService != "horch-linear" {
		t.Fatalf("linear %+v", l)
	}
	p, name, ok := c.Project("")
	if !ok || name != "myapp" || p.Repo != "you/myapp" {
		t.Fatalf("project %+v %q %v", p, name, ok)
	}
	if got := p.PlanFile("2026-03-14"); got != "docs/orchestration/2026-03-14.plan.md" {
		t.Fatal(got)
	}
	if got := p.Branch("2026-03-14"); got != "orchestration/2026-03-14" {
		t.Fatal(got)
	}
	if _, _, ok := c.Project("nope"); ok {
		t.Fatal("unexpected project")
	}
}

func TestUnknownKey(t *testing.T) {
	_, err := LoadFile(write(t, "[owner]\nprincipal = \"s\"\nbogus = 1\n"))
	if err == nil || !strings.Contains(err.Error(), "owner.bogus") {
		t.Fatalf("got %v", err)
	}
}

func TestSecretRejected(t *testing.T) {
	for _, body := range []string{
		"[integrations.linear]\napi_key = \"lin_abc123\"\n",
		"[integrations.linear]\nauth_token = \"lin_abc123\"\n",
		"[projects.x]\npassword = \"lin_abc123\"\n",
	} {
		_, err := LoadFile(write(t, body))
		if err == nil || !strings.Contains(err.Error(), "Keychain") {
			t.Fatalf("%q: got %v", body, err)
		}
		if strings.Contains(err.Error(), "lin_abc123") {
			t.Fatalf("error leaks value: %v", err)
		}
	}
	if _, err := LoadFile(write(t, "[integrations.linear]\napi_key_env = \"X\"\nkeychain_service = \"s\"\n")); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidConfigDoesNotExposeValues(t *testing.T) {
	for _, body := range []string{
		"[integrations.linear]\napi_key = lin_sensitive_value\n",
		"[agents.build]\nkind = \"lin_sensitive_value\"\n",
		"default_project = \"lin_sensitive_value\"\n",
		"[owner]\nprincipal = \"lin_sensitive_value\"\nunknown = 1\n",
	} {
		c, err := LoadFile(write(t, body))
		if err == nil {
			t.Fatal("expected refusal")
		}
		if strings.Contains(err.Error(), "lin_sensitive_value") || c.DefaultProject != "" || c.Owner.Principal != "" || c.Found || len(c.Agents) != 0 {
			t.Fatalf("invalid config exposed rejected values: %+v %v", c, err)
		}
	}
}

func TestValidate(t *testing.T) {
	for _, body := range []string{
		"[agents.build]\nkind = \"gpt\"\n",
		"[agents.build]\neffort = \"max\"\n",
		"[slots]\nlocal = -1\n",
		"[slots]\nmin_free_ram_pct = 101\n",
		"default_project = \"ghost\"\n",
	} {
		if _, err := LoadFile(write(t, body)); err == nil {
			t.Fatalf("%q: want error", body)
		}
	}
}

func TestPath(t *testing.T) {
	t.Setenv("HORCH_CONFIG", "/x/y.toml")
	if Path() != "/x/y.toml" {
		t.Fatal(Path())
	}
	t.Setenv("HORCH_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if Path() != "/xdg/horch/config.toml" {
		t.Fatal(Path())
	}
	t.Setenv("XDG_CONFIG_HOME", "relative")
	if !strings.HasSuffix(Path(), filepath.Join(".config", "horch", "config.toml")) {
		t.Fatal(Path())
	}
}

func TestLoadUsesHorchConfig(t *testing.T) {
	p := write(t, "[owner]\nprincipal = \"me\"\n")
	t.Setenv("HORCH_CONFIG", p)
	c, err := Load()
	if err != nil || !c.Found || c.File != p || c.Owner.Principal != "me" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLinearAPIKey(t *testing.T) {
	old := keychain
	t.Cleanup(func() { keychain = old })
	calls := 0
	keychain = func(service string) (string, error) {
		calls++
		if service != "svc" {
			return "", errors.New("no")
		}
		return "from-keychain", nil
	}
	c := Config{Integrations: Integrations{Linear: Linear{APIKeyEnv: "HORCH_TEST_LIN", KeychainService: "svc"}}}
	t.Setenv("HORCH_TEST_LIN", "from-env")
	if k, err := LinearAPIKey(c); err != nil || k != "from-env" || calls != 0 {
		t.Fatalf("%q %v calls=%d", k, err, calls)
	}
	t.Setenv("HORCH_TEST_LIN", "")
	k, err := LinearAPIKey(c)
	if runtime.GOOS == "darwin" {
		if err != nil || k != "from-keychain" {
			t.Fatalf("%q %v", k, err)
		}
	} else if err == nil {
		t.Fatal("want error off darwin")
	}
	c.Integrations.Linear.KeychainService = ""
	if _, err := LinearAPIKey(c); err == nil || !strings.Contains(err.Error(), "$HORCH_TEST_LIN") {
		t.Fatalf("got %v", err)
	}
	// default env name
	c.Integrations.Linear.APIKeyEnv = ""
	t.Setenv("LINEAR_API_KEY", "dflt")
	if k, _ := LinearAPIKey(c); k != "dflt" {
		t.Fatal(k)
	}
}

func TestMissing(t *testing.T) {
	t.Setenv("LINEAR_API_KEY", "")
	m := Config{File: "/f"}.Missing()
	if len(m) != 5 {
		t.Fatalf("%v", m)
	}
	t.Setenv("LINEAR_API_KEY", "secretvalue")
	c := Config{Found: true, Owner: Owner{Principal: "s"}, Projects: map[string]Project{"a": {}}}
	c.Integrations.Linear.Team = "T"
	if m := c.Missing(); len(m) != 0 {
		t.Fatalf("%v", m)
	}
	c.Integrations.Linear.Team = ""
	for _, s := range c.Missing() {
		if strings.Contains(s, "secretvalue") {
			t.Fatal("leak")
		}
	}
}

func TestWebPreferences(t *testing.T) {
	c, err := LoadFile(write(t, `[owner]
principal = "you"
[web]
listen = "127.0.0.1:7172"
owner_principal = "you@example.com"
identity_header = "X-Remote-User"
allow_local_writes = true
`))
	if err != nil {
		t.Fatal(err)
	}
	if w := c.WebSettings(); w.Listen != "127.0.0.1:7172" || w.OwnerPrincipal != "you@example.com" || w.IdentityHeader != "X-Remote-User" || !w.AllowLocalWrites {
		t.Fatalf("web: %+v", w)
	}
	defaults := (Config{Owner: Owner{Principal: "you"}}).WebSettings()
	if defaults.Listen != DefaultWebListen || defaults.OwnerPrincipal != "you" || defaults.IdentityHeader != "" || defaults.AllowLocalWrites {
		t.Fatalf("defaults: %+v", defaults)
	}
	for _, address := range []string{"bad", "127.0.0.1:no", "127.0.0.1:65536", "127.0.0.1:-1"} {
		if ValidateWebListen(address) == nil {
			t.Fatalf("accepted %q", address)
		}
	}
}

func TestWebIdentityHeaderValidation(t *testing.T) {
	for _, header := range []string{"X Remote User", "X-Remote-User\n", "身份"} {
		if (Config{Web: Web{IdentityHeader: header}}).Validate() == nil {
			t.Fatalf("accepted invalid header %q", header)
		}
	}
}

func TestRequiredChecksFallback(t *testing.T) {
	for _, tc := range []struct {
		value            string
		wantNil, wantErr bool
	}{
		{"", true, false}, {"required_checks = []", false, false}, {"required_checks = [\"test\", \"lint\"]", false, false}, {"required_checks = [\"\"]", false, true},
	} {
		p := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(p, []byte("[projects.myapp]\nrepo = \"you/myapp\"\n"+tc.value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := LoadFile(p)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: %v", tc.value, err)
		}
		if err == nil && (c.Projects["myapp"].RequiredChecks == nil) != tc.wantNil {
			t.Fatalf("fallback nil: %s", tc.value)
		}
	}
}

func TestReservedCallers(t *testing.T) {
	hash := HashCallerToken("t0ken")
	c, err := LoadFile(write(t, "[reserved_callers]\nowner-app = \""+hash+"\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ReservedNames(); len(got) != 1 || got[0] != "owner-app" {
		t.Fatalf("names: %v", got)
	}
	if !c.ProvesCaller("owner-app", "t0ken") || c.ProvesCaller("owner-app", "other") || c.ProvesCaller("owner-app", "") || c.ProvesCaller("someone", "t0ken") {
		t.Fatal("ProvesCaller accepts the wrong token or name")
	}
	for _, body := range []string{
		"[reserved_callers]\nhuman = \"" + hash + "\"\n",
		"[reserved_callers]\n\"w1:p1\" = \"" + hash + "\"\n",
		"[reserved_callers]\nowner-app = \"t0ken\"\n",
		"[reserved_callers]\nowner-app = \"sha256:abc\"\n",
	} {
		if _, err := LoadFile(write(t, body)); err == nil {
			t.Fatalf("accepted: %q", body)
		}
	}
}

func TestReserveCallerWritesTheTokenAndItsHash(t *testing.T) {
	path := write(t, "default_project = \"myapp\"\n\n[owner]\nprincipal = \"you\"\n\n[projects.myapp]\nrepo = \"you/myapp\"\n")
	tokenFile := filepath.Join(t.TempDir(), "state", "owner.token")
	if err := ReserveCaller(path, "owner-app", tokenFile, false); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(tokenFile); info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v", info.Mode().Perm())
	}
	c, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.ProvesCaller("owner-app", strings.TrimSpace(string(token))) || len(strings.TrimSpace(string(token))) != 64 {
		t.Fatal("the token on disk does not prove the reserved name")
	}
	if c.DefaultProject != "myapp" || c.Owner.Principal != "you" {
		t.Fatalf("the rest of the config changed: %+v", c)
	}
	text, _ := os.ReadFile(path)
	if strings.Contains(string(text), strings.TrimSpace(string(token))) {
		t.Fatal("the token itself is in the config file")
	}

	// A second name joins the table; the first keeps its token.
	other := filepath.Join(t.TempDir(), "other.token")
	if err := ReserveCaller(path, "second.app", other, false); err != nil {
		t.Fatal(err)
	}
	c, _ = LoadFile(path)
	if len(c.ReservedCallers) != 2 || !c.ProvesCaller("owner-app", strings.TrimSpace(string(token))) {
		t.Fatalf("after a second reservation: %v", c.ReservedNames())
	}

	// Taken names and existing files are left alone unless rotating.
	if err := ReserveCaller(path, "owner-app", filepath.Join(t.TempDir(), "x"), false); err == nil {
		t.Fatal("reserved a taken name")
	}
	if err := ReserveCaller(path, "third", tokenFile, false); err == nil {
		t.Fatal("overwrote a token file")
	}
	if err := ReserveCaller(path, "owner-app", tokenFile, true); err != nil {
		t.Fatal(err)
	}
	rotated, _ := os.ReadFile(tokenFile)
	c, _ = LoadFile(path)
	if string(rotated) == string(token) || c.ProvesCaller("owner-app", strings.TrimSpace(string(token))) || !c.ProvesCaller("owner-app", strings.TrimSpace(string(rotated))) || len(c.ReservedCallers) != 2 {
		t.Fatal("rotating did not replace the token")
	}
	for _, bad := range []string{"human", "Owner", "w1:p1", ""} {
		if err := ReserveCaller(path, bad, filepath.Join(t.TempDir(), "y"), false); err == nil {
			t.Fatalf("reserved %q", bad)
		}
	}
}

func TestReserveCallerStartsAConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "horch", "config.toml")
	tokenFile := filepath.Join(t.TempDir(), "owner.token")
	if err := ReserveCaller(path, "owner-app", tokenFile, false); err != nil {
		t.Fatal(err)
	}
	if c, err := LoadFile(path); err != nil || len(c.ReservedCallers) != 1 {
		t.Fatalf("new config: %v %v", c.ReservedNames(), err)
	}
}
