package httpapi

import (
	"context"
	"errors"
	"testing"
)

func TestPasswordWorkRejectsSaturationAndCanceledContext(t *testing.T) {
	passwordHashSlots <- struct{}{}
	if _, err := hashPassword(context.Background(), "example password"); !errors.Is(err, errPasswordCapacity) {
		t.Errorf("hash with occupied capacity returned %v", err)
	}
	if _, err := verifyPassword(context.Background(), "invalid", "example password"); !errors.Is(err, errPasswordCapacity) {
		t.Errorf("verification with occupied capacity returned %v", err)
	}
	<-passwordHashSlots

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashPassword(ctx, "example password"); !errors.Is(err, context.Canceled) {
		t.Errorf("hash with canceled context returned %v", err)
	}
	if _, err := verifyPassword(ctx, "invalid", "example password"); !errors.Is(err, context.Canceled) {
		t.Errorf("verification with canceled context returned %v", err)
	}
}
