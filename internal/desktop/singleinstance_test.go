package desktop

import "testing"

func TestAcquireDesktopInstanceIsExclusive(t *testing.T) {
	root := t.TempDir()
	first, already, err := acquireDesktopInstance(root)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if already {
		t.Fatal("first acquire reported an existing instance")
	}
	second, already, err := acquireDesktopInstance(root)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if !already || second != nil {
		t.Fatalf("second acquire = %v, %v, want already=true", second, already)
	}
	first.Release()

	third, already, err := acquireDesktopInstance(root)
	if err != nil {
		t.Fatalf("third acquire: %v", err)
	}
	if already || third == nil {
		t.Fatalf("third acquire after release = %v, %v", third, already)
	}
	third.Release()
}
