package auth

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// openccu-lite task 519: the recovery system's reset of the administrators - the flag consumed
// exactly once, a missing or unusable flag, the first-run state, a non-admin left alone.

func TestConsumeRecoveryFlag(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, ".doAdminPasswordReset")
	// none: nothing
	if ok, why, err := ConsumeRecoveryFlag(flag); ok || why != "" || err != nil {
		t.Fatalf("no flag: %v %q %v", ok, why, err)
	}
	// the recovery's: an empty file, used once
	_ = os.WriteFile(flag, nil, 0o644)
	if ok, why, err := ConsumeRecoveryFlag(flag); !ok || why != "" || err != nil {
		t.Fatalf("flag: %v %q %v", ok, why, err)
	}
	if _, err := os.Lstat(flag); !os.IsNotExist(err) {
		t.Fatalf("the flag is still there: %v", err)
	}
	if ok, _, _ := ConsumeRecoveryFlag(flag); ok {
		t.Fatal("used twice")
	}
	// a small file with content counts (touch over an old file, an editor's newline)
	_ = os.WriteFile(flag, []byte("\n"), 0o600)
	if ok, _, err := ConsumeRecoveryFlag(flag); !ok || err != nil {
		t.Fatalf("a newline: %v %v", ok, err)
	}
	// unusable: refused and removed, so it does not come back at every start
	target := filepath.Join(dir, "elsewhere")
	_ = os.WriteFile(target, nil, 0o644)
	cases := map[string]func(){
		"a symbolic link": func() { _ = os.Symlink(target, flag) },
		"directory":       func() { _ = os.Mkdir(flag, 0o755); _ = os.WriteFile(filepath.Join(flag, "x"), nil, 0o644) },
		"fifo":            func() { _ = syscall.Mkfifo(flag, 0o644) },
		"bytes":           func() { _ = os.WriteFile(flag, make([]byte, maxFlagSize+1), 0o644) },
	}
	for name, make := range cases {
		make()
		ok, why, err := ConsumeRecoveryFlag(flag)
		if ok || err != nil || !strings.Contains(why, name) {
			t.Errorf("%s: %v %q %v", name, ok, why, err)
		}
		if _, err := os.Lstat(flag); !os.IsNotExist(err) {
			t.Errorf("%s: not removed: %v", name, err)
		}
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("the link's target went: %v", err)
	}
	// a flag that cannot be removed is not used
	ro := filepath.Join(dir, "ro")
	_ = os.Mkdir(ro, 0o755)
	_ = os.WriteFile(filepath.Join(ro, "flag"), nil, 0o644)
	_ = os.Chmod(ro, 0o555)
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	if os.Geteuid() != 0 {
		if ok, _, err := ConsumeRecoveryFlag(filepath.Join(ro, "flag")); ok || err == nil {
			t.Errorf("unremovable flag used: %v %v", ok, err)
		}
	}
}

func TestRecoveryReset(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, ".doAdminPasswordReset")
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s, err := Open(dir, Options{SessionFile: SessionStorePath(dir), RestoreMethods: []string{MethodPassword, MethodPasskey}})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Setup("admin", "secret123")
	if err := s.CreateUserLevel("second", "second123", LevelAdminister, false); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser("bob", "bobsecret1", RoleUser, false); err != nil {
		t.Fatal(err)
	}
	_, _ = s.AddWebAuthn("admin", keyRecord("k1", true), "phone")
	_, _ = s.AddWebAuthn("bob", keyRecord("k2", true), "bob's phone")
	adminSess, _ := s.Login("admin", "secret123", "r", "a")
	bobSess, _ := s.Login("bob", "bobsecret1", "r", "a")
	full, _ := s.CreateToken("full", TokenOptions{Scopes: Scopes{ScopeAll}})
	authAdmin, _ := s.CreateToken("accounts", TokenOptions{Scopes: Scopes{ScopeAuthAdmin}})
	ha, _ := s.CreateToken("homeassistant", TokenOptions{Scopes: Scopes{ScopeMetaRead, ScopeLED}})
	if full == "" || authAdmin == "" || ha == "" {
		t.Fatal("tokens not made")
	}
	s.Close()

	// no flag: nothing changes
	if res, err := RecoveryReset(flag, dir, at); err != nil || res.Flag || len(res.Admins) != 0 {
		t.Fatalf("without the flag: %+v %v", res, err)
	}
	// an unusable flag: nothing changes either
	_ = os.Mkdir(flag, 0o755)
	if res, err := RecoveryReset(flag, dir, at); err != nil || res.Flag || res.Refused == "" {
		t.Fatalf("a directory: %+v %v", res, err)
	}
	s1, _ := Open(dir, Options{})
	if s1.SetupRequired() {
		t.Fatal("setup after an unusable flag")
	}
	s1.Close()

	_ = os.WriteFile(flag, nil, 0o644)
	res, err := RecoveryReset(flag, dir, at)
	if err != nil || !res.Flag || strings.Join(res.Admins, ",") != "admin,second" || strings.Join(res.Tokens, ",") != "accounts,full" || res.Passkeys != 1 {
		t.Fatalf("reset: %+v %v", res, err)
	}
	// exactly once: the second start finds no flag and leaves the new password alone
	if res, err := RecoveryReset(flag, dir, at.Add(time.Minute)); err != nil || res.Flag {
		t.Fatalf("twice: %+v %v", res, err)
	}

	s2, err := Open(dir, Options{SessionFile: SessionStorePath(dir), RestoreMethods: []string{MethodPassword, MethodPasskey}})
	if err != nil {
		t.Fatal(err)
	}
	if !s2.SetupRequired() {
		t.Fatal("no setup after the reset")
	}
	if pending, admins := s2.AccessReset(); !pending || strings.Join(admins, ",") != "admin,second" {
		t.Fatalf("access reset: %v %v", pending, admins)
	}
	if s2.Validate(adminSess.ID) != nil {
		t.Error("the administrator's session outlived the reset")
	}
	if s2.HasWebAuthn("admin") {
		t.Error("the administrator's passkey is left")
	}
	if _, err := s2.Login("admin", "secret123", "r", "a"); err != ErrInvalidCredentials {
		t.Errorf("the old password: %v", err)
	}
	// the non-admin: password, passkey, session as they were
	if s2.Validate(bobSess.ID) == nil || !s2.HasWebAuthn("bob") {
		t.Error("bob was touched")
	}
	if _, err := s2.Login("bob", "bobsecret1", "r", "a"); err != nil {
		t.Errorf("bob's password: %v", err)
	}
	// the tokens: the account managers gone, the integration's kept
	if s2.ValidateAnyRange(full) != nil || s2.ValidateAnyRange(authAdmin) != nil {
		t.Error("an administrative token survived")
	}
	if s2.ValidateAnyRange(ha) == nil {
		t.Error("the integration's token was revoked")
	}
	// the notice
	if r := s2.ConsoleResets(at.Add(-ConsoleResetNotice)); len(r) != 2 || r[0].Via != ResetViaRecovery {
		t.Errorf("resets: %+v", r)
	}
	// the welcome page: a non-admin's name is refused, a reset admin's password set
	if err := s2.Setup("bob", "whatever12"); err != ErrSetupDone {
		t.Errorf("setup as bob: %v", err)
	}
	if err := s2.Setup("admin", "newsecret1"); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if s2.SetupRequired() {
		t.Error("still setup after the new password")
	}
	if err := s2.Setup("second", "newsecret2"); err != ErrSetupDone {
		t.Errorf("a second setup: %v", err)
	}
	if _, err := s2.Login("admin", "newsecret1", "r", "a"); err != nil {
		t.Errorf("the new password: %v", err)
	}
	if s2.MustChangePassword("admin") {
		t.Error("must change after the setup")
	}
	// the other reset administrator: no login until an administrator sets a password
	if _, err := s2.Login("second", "second123", "r", "a"); err != ErrInvalidCredentials {
		t.Errorf("second's old password: %v", err)
	}
	if err := s2.SetPassword("second", "second456", nil, ""); err != nil {
		t.Fatal(err)
	}
	for _, a := range s2.Users() {
		if a.RecoveryReset {
			t.Errorf("%s still marked", a.Name)
		}
	}
}

// After the reset the welcome page may also make a new administrator.
func TestRecoveryResetSetupNewAdmin(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, Options{})
	_ = s.Setup("admin", "secret123")
	s.Close()
	if admins, _, _, err := RecoveryResetAuth(dir, time.Now()); err != nil || len(admins) != 1 {
		t.Fatalf("%v %v", admins, err)
	}
	s2, _ := Open(dir, Options{})
	if err := s2.Setup("neu", "newsecret1"); err != nil {
		t.Fatal(err)
	}
	if s2.SetupRequired() {
		t.Error("setup after a new administrator")
	}
	// a console reset afterwards is the console's again
	if _, _, err := ConsoleResetAuth(dir, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	s3, _ := Open(dir, Options{})
	for _, r := range s3.ConsoleResets(time.Now().Add(-time.Hour)) {
		if r.User == "admin" && r.Via != "" {
			t.Errorf("console reset still says %q", r.Via)
		}
	}
	// no accounts at all: nothing to reset
	empty := t.TempDir()
	if admins, tokens, _, err := RecoveryResetAuth(empty, time.Now()); err != nil || admins != nil || tokens != nil {
		t.Errorf("empty: %v %v %v", admins, tokens, err)
	}
}
