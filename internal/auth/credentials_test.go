package auth

import "testing"

func TestPasswordHashUsesArgon2idAndVerifies(t *testing.T) {
	encoded, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) < 30 || encoded[:8] != "argon2id" {
		t.Fatalf("unexpected password hash encoding: %q", encoded)
	}
	if !VerifyPassword(encoded, "correct horse battery staple") {
		t.Fatal("correct password did not verify")
	}
	if VerifyPassword(encoded, "incorrect password") {
		t.Fatal("incorrect password verified")
	}
}

func TestMalformedPasswordHashDoesNotVerify(t *testing.T) {
	if VerifyPassword("malformed", "some password") {
		t.Fatal("malformed password hash verified")
	}
}

func TestOpaqueTokensHaveHighEntropyAndAreHashed(t *testing.T) {
	first, err := NewOpaqueToken()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewOpaqueToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) < 40 || first == second {
		t.Fatalf("opaque token generation failed: first=%q second=%q", first, second)
	}
	if HashToken(first) == first || len(HashToken(first)) != 64 {
		t.Fatal("token digest was not a SHA-256 hex value")
	}
}
