package auth

import "testing"

func TestHashVerify(t *testing.T) {
	h, err := HashPassword("s3cret-pw")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(h, "s3cret-pw") {
		t.Error("correct password rejected")
	}
	if VerifyPassword(h, "wrong") {
		t.Error("wrong password accepted")
	}
	// Two hashes of the same password differ (random salt).
	h2, _ := HashPassword("s3cret-pw")
	if h == h2 {
		t.Error("expected distinct salts")
	}
}

func TestVerifyMalformed(t *testing.T) {
	for _, bad := range []string{"", "plain", "pbkdf2$x$y$z", "bcrypt$1$a$b", "pbkdf2$1$!$!"} {
		if VerifyPassword(bad, "x") {
			t.Errorf("malformed hash %q verified true", bad)
		}
	}
}

func TestSessionTokenUnique(t *testing.T) {
	a, _ := NewSessionToken()
	b, _ := NewSessionToken()
	if a == b || len(a) != 64 {
		t.Errorf("tokens not unique/length: %q %q", a, b)
	}
}

func TestTimingSafeVerify(t *testing.T) {
	hash, err := HashPassword("s3cret-password")
	if err != nil {
		t.Fatal(err)
	}
	if !TimingSafeVerify(hash, true, "s3cret-password") {
		t.Error("existing user, correct password should verify")
	}
	if TimingSafeVerify(hash, true, "wrong") {
		t.Error("existing user, wrong password must not verify")
	}
	// Non-existent user: always false, and must not panic on an empty hash.
	if TimingSafeVerify("", false, "anything") {
		t.Error("non-existent user must not verify")
	}
}
