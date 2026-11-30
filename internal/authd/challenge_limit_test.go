package authd

import (
	"bytes"
	"testing"
	"time"
)

func TestSealRefusesOversizedData(t *testing.T) {
	c := NewChallengeCodec([]byte("test-key-test-key-test-key-test!"))

	if _, err := c.Seal(PurposeChallenge, make([]byte, maxSealedData+1), time.Minute); err != errSealTooLarge {
		t.Fatalf("oversized data: err = %v, want errSealTooLarge", err)
	}

	tok, err := c.Seal(PurposeChallenge, make([]byte, maxSealedData), time.Minute)
	if err != nil {
		t.Fatalf("data at the limit must seal: %v", err)
	}
	got, err := c.Open(PurposeChallenge, tok)
	if err != nil || !bytes.Equal(got, make([]byte, maxSealedData)) {
		t.Fatalf("round trip at the limit failed: err = %v", err)
	}
}
