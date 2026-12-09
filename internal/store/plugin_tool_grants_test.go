package store

import (
	"context"
	"testing"
)

func TestPluginToolGrants(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	if err := st.GrantPluginTool(ctx, "caller", "callee", "lookup", "admin"); err != nil {
		t.Fatal(err)
	}
	granted, err := st.PluginToolGranted(ctx, "caller", "callee", "lookup")
	if err != nil || !granted {
		t.Fatalf("granted=%v err=%v", granted, err)
	}
	if granted, _ := st.PluginToolGranted(ctx, "caller", "callee", "other"); granted {
		t.Fatal("a different tool matched")
	}
	if granted, _ := st.PluginToolGranted(ctx, "other", "callee", "lookup"); granted {
		t.Fatal("a different caller matched")
	}

	if err := st.GrantPluginTools(ctx, "caller", "callee", []string{"one", "two"}, "admin"); err != nil {
		t.Fatal(err)
	}
	grants, err := st.PluginToolGrants(ctx, "callee")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 3 {
		t.Fatalf("grants = %+v", grants)
	}

	if err := st.RevokePluginTool(ctx, "caller", "callee", "lookup"); err != nil {
		t.Fatal(err)
	}
	if granted, _ := st.PluginToolGranted(ctx, "caller", "callee", "lookup"); granted {
		t.Fatal("revoked grant still applies")
	}
	if err := st.RevokePluginTools(ctx, "caller", "callee"); err != nil {
		t.Fatal(err)
	}
	if grants, _ := st.PluginToolGrants(ctx, "callee"); len(grants) != 0 {
		t.Fatalf("grants after whole revoke = %+v", grants)
	}

	// Uninstalling either side removes the authorization rows in both roles.
	if err := st.GrantPluginTool(ctx, "a", "b", "t", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPluginTool(ctx, "b", "c", "t", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePluginState(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if grants, _ := st.PluginToolGrants(ctx, "b"); len(grants) != 0 {
		t.Fatalf("callee grants left after uninstall: %+v", grants)
	}
	granted, _ = st.PluginToolGranted(ctx, "b", "c", "t")
	if granted {
		t.Fatal("caller grants left after uninstall")
	}
}
