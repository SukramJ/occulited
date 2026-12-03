package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// occulited task 22: the console's credential - an ephemeral token for `occulited update`, with
// the update's scopes, accepted from the loopback alone (behind lighttpd a request carries the
// browser's address), and minted anew at every start.
func TestConsoleToken(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := s.MintConsoleToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		remote string
		ok     bool
	}{{"127.0.0.1", true}, {"::1", true}, {"192.168.1.20", false}, {"", false}} {
		sess := s.ValidateFrom(secret, c.remote)
		if (sess != nil) != c.ok {
			t.Errorf("from %q: %+v, want accepted %v", c.remote, sess, c.ok)
			continue
		}
		if sess != nil && (sess.User != "token:console" || !sess.Scopes.Has(ScopePower) || !sess.Scopes.Has(ScopeBackup) || !sess.Scopes.Has(ScopeSystemRead) || sess.Scopes.Has(ScopeSystemWrite)) {
			t.Errorf("from %q: %+v", c.remote, sess)
		}
	}
	// a new start: the old secret is gone
	again, err := s.MintConsoleToken()
	if err != nil || again == secret || s.ValidateFrom(secret, "127.0.0.1") != nil || s.ValidateFrom(again, "127.0.0.1") == nil {
		t.Errorf("re-mint: %v", err)
	}
}

// occulited task 210: `occulited token delete` revokes a stored token by name or by the prefix the
// list shows, while the daemon runs: the daemon refuses it at its next check, its own later saves
// do not bring it back, and the gate's mirror loses its file at once.
func TestConsoleDeleteToken(t *testing.T) {
	dir := t.TempDir()
	gate := filepath.Join(dir, "run", "gate-tokens")
	daemon, err := Open(dir, Options{SessionDir: filepath.Join(dir, "run", "sessions")})
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Setup("admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{}
	for _, n := range []string{"lab", "reader", "kept"} {
		s, err := ConsoleCreateToken(dir, n, TokenOptions{Scopes: Scopes{ScopeMetaRead, AddonScope("hmm")}}, ConsoleGate{Dir: gate})
		if err != nil {
			t.Fatal(err)
		}
		secrets[n] = s
	}
	for _, tc := range []struct {
		which, want, err string
	}{
		{which: "lab", want: "lab"},
		{which: secrets["reader"][:12], want: "reader"}, // the prefix as the list shows it, olt_ included
		{which: "olt_", err: "no token"},                // no prefix at all
		{which: "lab", err: "no token"},                 // gone already
		{which: "nobody", err: "no token"},
	} {
		name, err := ConsoleDeleteToken(dir, tc.which, ConsoleGate{Dir: gate})
		if tc.err != "" {
			if err == nil || !errors.Is(err, ErrUnknownToken) || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: %q %v, want an error with %q", tc.which, name, err, tc.err)
			}
			continue
		}
		if err != nil || name != tc.want {
			t.Errorf("%q: %q %v, want %q", tc.which, name, err, tc.want)
		}
		if _, err := os.Stat(filepath.Join(gate, hashToken(secrets[tc.want]))); !os.IsNotExist(err) {
			t.Errorf("%s: its file is still in the gate's mirror: %v", tc.want, err)
		}
	}
	// the running daemon: refuses the deleted ones, keeps the other, and its own save does not
	// write them back
	for _, n := range []string{"lab", "reader"} {
		if daemon.Validate(secrets[n]) != nil {
			t.Errorf("the daemon still takes %s", n)
		}
	}
	if daemon.Validate(secrets["kept"]) == nil {
		t.Error("the daemon lost the kept token")
	}
	if err := daemon.CreateUser("bob", "bobsecret1", RoleUser, false); err != nil {
		t.Fatal(err)
	}
	fresh, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := tokenNames(fresh); got != "kept" {
		t.Errorf("after the daemon's save: tokens %s", got)
	}
	list, err := ConsoleTokens(dir)
	if err != nil || len(list) != 1 || list[0].Name != "kept" || list[0].Hash != "" {
		t.Errorf("list %+v %v", list, err)
	}
}

// Two tokens whose prefixes are the same: the prefix names neither, the name does.
func TestConsoleDeleteTokenSharedPrefix(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Setup("admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"aa", "bb"} {
		if _, err := s.CreateToken(n, TokenOptions{Scopes: Scopes{ScopeMetaRead}}); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	for _, tk := range s.tokens {
		tk.Prefix = "abcdefgh"
	}
	err = s.save()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ConsoleDeleteToken(dir, "olt_abcdefgh", ConsoleGate{}); err == nil || !strings.Contains(err.Error(), "aa, bb") {
		t.Errorf("a shared prefix: %v", err)
	}
	if name, err := ConsoleDeleteToken(dir, "bb", ConsoleGate{}); err != nil || name != "bb" {
		t.Errorf("by name: %q %v", name, err)
	}
	if name, err := ConsoleDeleteToken(dir, "abcdefgh", ConsoleGate{}); err != nil || name != "aa" {
		t.Errorf("the prefix, now unique: %q %v", name, err)
	}
}
