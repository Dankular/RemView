package session

import (
	"testing"
	"time"
)

func TestIdentityValidFor(t *testing.T) {
	id, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if !id.ValidFor(time.Hour) {
		t.Fatal("fresh identity should be valid for an hour")
	}
	if id.ValidFor(48 * time.Hour) {
		t.Fatal("identity lasts 24 h, not 48")
	}
}
