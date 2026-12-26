package broker

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The kit in these tests is plainly fake.
type mapKit map[string]string

func (m mapKit) Read(name string) ([]byte, error) {
	v, ok := m[name]
	if !ok {
		return nil, errors.New("no " + name)
	}
	return []byte(v), nil
}

type fakeOpener struct {
	mu       sync.Mutex
	b        *Broker
	already  bool
	err      error
	opened   int
	closed   int
	closeErr error
	closing  func() // what the closing play sees
	gotPass  string
	gotShare string
}

func (f *fakeOpener) Open(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	if p, err := f.b.VaultPassword(false); err == nil {
		f.gotPass = string(p)
	}
	if s, err := f.b.Share(); err == nil {
		f.gotShare = string(s)
	}
	return f.already, f.err
}

func (f *fakeOpener) Close(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	if f.closing != nil {
		f.closing()
	}
	return f.closeErr
}

type fakeKeys struct {
	empty    bool
	loaded   int
	lifetime time.Duration
	cleared  int
}

func (k *fakeKeys) Load(_ []byte, l time.Duration) error {
	k.loaded++
	k.lifetime = l
	k.empty = false
	return nil
}
func (k *fakeKeys) Clear() { k.cleared++; k.empty = true }

// The base32 form of the RFC key, made here so no key-like literal sits in the repo.
var testSecret = b32.EncodeToString(rfcKey)

func setup(t *testing.T) (*Broker, *fakeOpener, *fakeKeys, *time.Time) {
	t.Helper()
	now := time.Unix(1234567890, 0)
	b := &Broker{
		Kit: mapKit{CredTOTP: testSecret, CredVaultPassword: "vault-pass-not-real",
			CredUnsealShare: "share-not-real", CredSessionKey: "key-not-real"},
		Keys:      &fakeKeys{},
		StatePath: filepath.Join(t.TempDir(), "state", "broker.json"),
		Length:    4 * time.Hour,
		Now:       func() time.Time { return now },
	}
	op := &fakeOpener{b: b}
	b.Opener = op
	return b, op, b.Keys.(*fakeKeys), &now
}

func goodCode(now time.Time) string { return code(rfcKey, uint64(now.Unix())/totpStep) }

func TestAGoodCodeOpensASession(t *testing.T) {
	b, op, keys, now := setup(t)
	st, err := b.Open(context.Background(), goodCode(*now), "100.1")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Open || st.Thread != "100.1" || !st.Until.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("status = %+v", st)
	}
	if op.gotPass != "vault-pass-not-real" || op.gotShare != "share-not-real" {
		t.Fatalf("the play got %q and %q", op.gotPass, op.gotShare)
	}
	if keys.loaded != 1 || keys.lifetime != 4*time.Hour {
		t.Fatalf("keys = %+v", keys)
	}
	if _, err := b.Share(); err == nil {
		t.Fatal("the share was given again after the session opened")
	}
	if p, err := b.VaultPassword(false); err != nil || string(p) != "vault-pass-not-real" {
		t.Fatal("no vault password in an open session")
	}
}

func TestACodeWorksOnlyOnce(t *testing.T) {
	b, _, _, now := setup(t)
	c := goodCode(*now)
	if _, err := b.Open(context.Background(), c, "100.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(context.Background(), c, "100.1"); !errors.Is(err, ErrBadCode) {
		t.Fatalf("a used code: %v", err)
	}
}

func TestFiveWrongCodesLockIt(t *testing.T) {
	b, op, _, now := setup(t)
	for i := 1; i <= MaxWrong; i++ {
		_, err := b.Open(context.Background(), "000000", "100.1")
		if i < MaxWrong && !errors.Is(err, ErrBadCode) || i == MaxWrong && !errors.Is(err, ErrLocked) {
			t.Fatalf("wrong code %d: %v", i, err)
		}
	}
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); !errors.Is(err, ErrLocked) {
		t.Fatalf("a good code after the lock: %v", err)
	}
	if op.opened != 0 {
		t.Fatal("OpenBao was opened while locked")
	}
	// The lock survives a restart, and a reset at the terminal clears it.
	b2 := &Broker{Kit: b.Kit, Opener: op, Keys: b.Keys, StatePath: b.StatePath, Length: b.Length, Now: b.Now}
	if !b2.Status().Locked {
		t.Fatal("the lock did not survive a restart")
	}
	if err := b2.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := b2.Open(context.Background(), goodCode(*now), "100.1"); err != nil {
		t.Fatalf("after a reset: %v", err)
	}
}

func TestARightCodeClearsTheCount(t *testing.T) {
	b, _, _, now := setup(t)
	for i := 0; i < MaxWrong-1; i++ {
		b.Open(context.Background(), "000000", "100.1")
	}
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); err != nil {
		t.Fatal(err)
	}
	b.Close(context.Background(), "100.1")
	*now = now.Add(time.Minute)
	b.Open(context.Background(), "000000", "100.1")
	if b.Status().Locked {
		t.Fatal("locked by one wrong code after a right one")
	}
}

func TestAFreshCodeExtendsAndAnotherThreadIsRefused(t *testing.T) {
	b, op, keys, now := setup(t)
	b.Open(context.Background(), goodCode(*now), "100.1")
	*now = now.Add(time.Hour)
	if _, err := b.Open(context.Background(), goodCode(*now), "200.1"); !errors.Is(err, ErrOtherThread) {
		t.Fatalf("another thread: %v", err)
	}
	st, err := b.Open(context.Background(), goodCode(*now), "100.1")
	if err != nil || !st.Until.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("extend: %+v, %v", st, err)
	}
	if op.opened != 1 || keys.loaded != 2 {
		t.Fatalf("opened %d, keys loaded %d", op.opened, keys.loaded)
	}
}

func TestCloseTakesTheKitBackAndSeals(t *testing.T) {
	b, op, keys, now := setup(t)
	b.Open(context.Background(), goodCode(*now), "100.1")
	if _, err := b.Close(context.Background(), "200.1"); !errors.Is(err, ErrOtherThread) {
		t.Fatalf("closed from another thread: %v", err)
	}
	if _, err := b.Close(context.Background(), "100.1"); err != nil {
		t.Fatal(err)
	}
	if op.closed != 1 || !keys.empty || b.Status().Open {
		t.Fatalf("closed %d, cleared %d, status %+v", op.closed, keys.cleared, b.Status())
	}
	if _, err := b.VaultPassword(false); !errors.Is(err, ErrSealed) {
		t.Fatal("the vault password outlived the session")
	}
}

func TestItSealsOnlyWhatItOpened(t *testing.T) {
	b, op, _, now := setup(t)
	op.already = true // opened at the terminal
	b.Open(context.Background(), goodCode(*now), "100.1")
	b.Close(context.Background(), "100.1")
	if op.closed != 0 {
		t.Fatal("the broker sealed a session it did not open")
	}
}

func TestAFailedOpenTakesTheKitBack(t *testing.T) {
	b, op, keys, now := setup(t)
	op.err = errors.New("play failed")
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); err == nil {
		t.Fatal("a failed play opened a session")
	}
	if keys.cleared != 1 || b.Status().Open {
		t.Fatal("the kit was left out")
	}
	if _, err := b.VaultPassword(false); err == nil {
		t.Fatal("the vault password outlived a failed open")
	}
}

func TestTheTimeLimitClosesIt(t *testing.T) {
	b, op, _, now := setup(t)
	b.Length = 50 * time.Millisecond
	real := time.Now()
	b.Now = func() time.Time { return now.Add(time.Since(real)) }
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	op.mu.Lock()
	closed := op.closed
	op.mu.Unlock()
	if closed != 1 || b.Status().Open {
		t.Fatalf("closed %d, status %+v", closed, b.Status())
	}
}

func TestARestartClosesTheLeftSession(t *testing.T) {
	b, op, _, now := setup(t)
	b.Open(context.Background(), goodCode(*now), "100.1")
	b2 := &Broker{Kit: b.Kit, Opener: op, Keys: &fakeKeys{}, StatePath: b.StatePath, Length: b.Length, Now: b.Now}
	if err := b2.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if op.closed != 1 || b2.Status().Open {
		t.Fatal("the session left from before the restart is still open")
	}
}

func TestTheClosingPlayHasTheKitAndNothingElseDoes(t *testing.T) {
	b, op, keys, now := setup(t)
	b.Open(context.Background(), goodCode(*now), "100.1")
	ran := false
	op.closing = func() {
		ran = true
		if p, err := b.VaultPassword(true); err != nil || string(p) != "vault-pass-not-real" {
			t.Errorf("the closing play has no vault password: %v", err)
		}
		if _, err := b.VaultPassword(false); !errors.Is(err, ErrSealed) {
			t.Error("another playbook got the vault password while closing")
		}
		if keys.empty {
			t.Error("the closing play has no session key")
		}
		if st := b.Status(); st.Open || !st.Closing {
			t.Errorf("status while closing: %+v", st)
		}
	}
	st, err := b.Close(context.Background(), "100.1")
	if err != nil || !ran || st.Open || st.Closing || !keys.empty {
		t.Fatalf("ran %v, %v, status %+v, keys %+v", ran, err, st, keys)
	}
	if _, err := b.VaultPassword(true); !errors.Is(err, ErrSealed) {
		t.Fatal("the vault password outlived the close")
	}
}

func TestAFailedCloseIsNotCalledSealed(t *testing.T) {
	b, op, keys, now := setup(t)
	b.Open(context.Background(), goodCode(*now), "100.1")
	op.closeErr = errors.New("play failed")
	st, err := b.Close(context.Background(), "100.1")
	if err == nil || !st.Closing || !keys.empty {
		t.Fatalf("%v, status %+v, keys %+v", err, st, keys)
	}
	if b.timer == nil {
		t.Fatal("it is not tried again")
	}
	*now = now.Add(time.Minute)
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); !errors.Is(err, ErrClosing) {
		t.Fatalf("opened over a failed close: %v", err)
	}
	// It survives a restart, which tries again.
	op.closeErr = nil
	b2 := &Broker{Kit: b.Kit, Opener: op, Keys: &fakeKeys{}, StatePath: b.StatePath, Length: b.Length, Now: b.Now}
	if !b2.Status().Closing {
		t.Fatal("the failed close was forgotten")
	}
	if err := b2.Recover(context.Background()); err != nil || b2.Status().Closing {
		t.Fatalf("%v, status %+v", err, b2.Status())
	}
	b.timer.Stop()
}
