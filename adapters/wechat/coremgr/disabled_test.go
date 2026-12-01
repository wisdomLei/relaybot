package coremgr

import (
	"context"
	"errors"
	"testing"
)

func TestDisabledManagerReportsUnavailableWithoutCore(t *testing.T) {
	manager := NewDisabled(Options{Addr: "127.0.0.1:18080"})
	if manager.Enabled() {
		t.Fatal("disabled manager reports itself enabled")
	}
	if _, err := manager.LoginStatus(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("LoginStatus error = %v, want ErrDisabled", err)
	}
	status := manager.Status()
	if status.Running || status.Managed || status.LastError == "" {
		t.Fatalf("unexpected status: %+v", status)
	}
	manager.Run(context.Background()) // must return immediately
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
