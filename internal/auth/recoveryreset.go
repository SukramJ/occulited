package auth

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"time"
)

// The recovery system's way back in (openccu-lite task 519, upstream OpenCCU #4778): its "Reset
// Admin Passwords" action - a POST with the recovery's CSRF check and run lock (B-375) - leaves
// RecoveryResetFlag on the userfs and reboots. At the next start of occulited, before the daemon
// runs, `occulited admin recovery-reset` (root, the unit's ExecStartPre) consumes the flag:
// every administrator account goes back to the first-run state - no password, no passkeys, its
// sessions ended - and the API tokens that could manage accounts (Full access or auth:admin) are
// revoked. The welcome page then asks for an administrator's new password (SetupRequired), and
// the Status page says for a week that access was reset through the recovery (ConsoleResets,
// Via "recovery"). Identity-provider login stays as configured; other accounts and tokens are not
// touched. Whoever can start the recovery - physical access, or an administrator - could already
// erase the system with its factory reset, so this opens nothing new.

// RecoveryResetFlag is what the recovery's action creates (the same name as upstream's, so its
// CGI is upstream's): on the userfs, /userfs in the recovery and /usr/local in the system.
const RecoveryResetFlag = "/usr/local/.doAdminPasswordReset"

// ResetViaRecovery is ConsoleReset's Via for a reset through the recovery.
const ResetViaRecovery = "recovery"

// maxFlagSize: the recovery touches an empty file; anything bigger was not made by it.
const maxFlagSize = 4096

// RecoveryResult is what a consumed flag did.
type RecoveryResult struct {
	// Flag is true when a usable flag was found (and consumed)
	Flag bool
	// Refused names why a flag that was there was not used ("" when it was, or none was there)
	Refused string
	Admins  []string
	Tokens  []string
	// Passkeys is how many administrator passkeys went
	Passkeys int
}

// ConsumeRecoveryFlag removes the recovery's flag and says whether it was a usable one: a regular
// file (no link, no directory, no fifo) of at most maxFlagSize bytes. It is removed before the
// reset is done, whatever it was, so a flag is used at most once: a failure after the removal
// costs a new round through the recovery, never a second reset of passwords set in between.
// No flag: (false, "", nil).
func ConsumeRecoveryFlag(path string) (ok bool, refused string, err error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		refused = "a symbolic link"
	case st.IsDir():
		refused = "a directory"
	case st.Mode()&fs.ModeNamedPipe != 0:
		refused = "a fifo"
	case !st.Mode().IsRegular():
		refused = "not a regular file"
	case st.Size() > maxFlagSize:
		refused = fmt.Sprintf("%d bytes (the recovery leaves an empty file)", st.Size())
	}
	if st.IsDir() {
		err = os.RemoveAll(path)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		return false, refused, fmt.Errorf("the flag could not be removed, so it is not used: %w", err)
	}
	return refused == "", refused, nil
}

// RecoveryReset consumes the flag and, when it was usable, resets the administrators' access in
// dir's users.json (RecoveryResetAuth).
func RecoveryReset(flag, dir string, now time.Time) (RecoveryResult, error) {
	ok, refused, err := ConsumeRecoveryFlag(flag)
	res := RecoveryResult{Flag: ok, Refused: refused}
	if err != nil || !ok {
		return res, err
	}
	admins, tokens, passkeys, err := RecoveryResetAuth(dir, now)
	res.Admins, res.Tokens, res.Passkeys = admins, tokens, passkeys
	return res, err
}

// RecoveryResetAuth puts every administrator account back into the first-run state: the password
// and the passkeys removed, the reset recorded (ConsoleReset, ResetVia, RecoveryReset), its
// stored sessions ended; and revokes every API token with Full access or auth:admin. Accounts at
// other levels, their sessions and the other tokens stay. It answers the accounts and tokens, by
// name, and the passkeys removed.
func RecoveryResetAuth(dir string, now time.Time) (admins, tokens []string, passkeys int, err error) {
	s, err := Open(dir, Options{})
	if err != nil {
		return nil, nil, 0, err
	}
	s.mu.Lock()
	at := now.UTC()
	for _, u := range s.users {
		if u.Level != LevelAdminister {
			continue
		}
		passkeys += len(u.WebAuthn)
		u.Hash, u.MustChangePW, u.WebAuthn = "", false, nil
		u.ConsoleReset, u.ResetVia, u.RecoveryReset = &at, ResetViaRecovery, true
		admins = append(admins, u.Name)
	}
	kept := s.tokens[:0]
	for _, t := range s.tokens {
		if t.Scopes.Has(ScopeAuthAdmin) { // Full access covers it
			tokens = append(tokens, t.Name)
			delete(s.usage, t.Name)
			continue
		}
		kept = append(kept, t)
	}
	s.tokens = kept
	sort.Strings(admins)
	sort.Strings(tokens)
	if len(admins) == 0 && len(tokens) == 0 {
		s.mu.Unlock()
		return nil, nil, 0, nil
	}
	err = s.save()
	s.mu.Unlock()
	if err != nil {
		return nil, nil, 0, err
	}
	for _, name := range admins {
		if e := endAccountSessions(dir, name); e != nil && err == nil {
			err = fmt.Errorf("the accounts are reset, but the stored sessions of %s could not be ended: %w", name, e)
		}
	}
	return admins, tokens, passkeys, err
}

// accessResetPending is true while the recovery's reset waits for a new administrator password:
// an administrator was reset through the recovery and none has a password yet. Called with s.mu
// held.
func (s *Store) accessResetPending() bool {
	reset := false
	for _, u := range s.users {
		if u.Level != LevelAdminister {
			continue
		}
		if u.Hash != "" {
			return false
		}
		reset = reset || u.RecoveryReset
	}
	return reset
}

// AccessReset says whether the welcome page sets a new administrator password after the
// recovery's reset, and which administrators wait for one (by name).
func (s *Store) AccessReset() (pending bool, admins []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reload()
	if !s.accessResetPending() {
		return false, nil
	}
	for _, u := range s.users {
		if u.Level == LevelAdminister && u.RecoveryReset && u.Hash == "" {
			admins = append(admins, u.Name)
		}
	}
	sort.Strings(admins)
	return true, admins
}

// setupAfterReset is Setup while the recovery's reset is pending: the password of one of the
// reset administrators, or a new administrator. Called with s.mu held.
func (s *Store) setupAfterReset(name, pw string) error {
	u, ok := s.users[name]
	if !ok {
		return s.createLocked(name, &pw, LevelAdminister, false)
	}
	if u.Level != LevelAdminister || !u.RecoveryReset || u.Hash != "" {
		return ErrSetupDone
	}
	h, err := HashPassword(pw)
	if err != nil {
		return err
	}
	u.Hash, u.MustChangePW, u.RecoveryReset = h, false, false
	return s.save()
}
