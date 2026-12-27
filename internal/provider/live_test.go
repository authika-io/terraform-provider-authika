package provider

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestLive runs against the real administration example of authika-io/authika.
func TestLive(t *testing.T) {
	binary := os.Getenv("AUTHIKA_ADMIN_EXAMPLE")
	if binary == "" {
		t.Skip("set AUTHIKA_ADMIN_EXAMPLE to the built example")
	}
	file := filepath.Join(t.TempDir(), "credentials")
	server := exec.Command(binary, file)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	credentials := map[string]string{}
	for deadline := time.Now().Add(10 * time.Second); len(credentials) < 4; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the example did not start")
		}
		handle, err := os.Open(file)
		if err != nil {
			continue
		}
		for lines := bufio.NewScanner(handle); lines.Scan(); {
			if name, _, ok := strings.Cut(lines.Text(), ":"); ok {
				credentials[name] = lines.Text()
			}
		}
		handle.Close()
	}
	body := user("tf-alice", "one", "enabled = false") +
		"resource \"authika_client\" \"a\" {\n  id = \"tf-web\"\n  label = \"web\"\n}\n"
	use := func(name string) func() { return func() { os.Setenv(credentialEnv, credentials[name]) } }
	t.Setenv(credentialEnv, "")
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: serve(connect), Steps: []resource.TestStep{
		{PreConfig: use("east-view"), Config: config("east", body), ExpectError: text("cannot change this realm")},
		{PreConfig: use("east-admin"), Config: config("east", body), Check: attribute("enabled", "false")},
		{ResourceName: "authika_user.a", ImportState: true, ImportStateId: "east/tf-alice", ImportStateVerify: true},
		{Config: config("east", strings.Replace(body, "enabled = false", "", 1)), Check: attribute("enabled", "true")},
		// A viewer can plan but not apply.
		{PreConfig: use("east-view"), Config: config("east", strings.Replace(body, "enabled = false", "", 1)), PlanOnly: true},
		{PreConfig: use("east-admin"), Config: config("east", strings.Replace(body, "enabled = false", "", 1)), PlanOnly: true},
	}})
}
