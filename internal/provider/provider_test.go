package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/authika-io/authika-go"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

type factories = map[string]func() (tfprotov6.ProviderServer, error)

type realms map[string]*directory

func newRealms() realms {
	r := realms{}
	for _, name := range []string{"east", "west"} {
		r[name] = &directory{name, newFake(), newFake()}
	}
	return r
}

func (r realms) users(realm string) *fake { return r[realm].users.(*fake) }

func (r realms) factories() factories {
	return serve(func(realm, credential string) (*directory, error) {
		if _, err := connect(realm, credential); err != nil {
			return nil, err
		}
		return r[realm], nil
	})
}

func serve(connect connector) factories {
	return factories{"authika": providerserver.NewProtocol6WithError(newWith("test", connect)())}
}

func config(realm, body string) string {
	return fmt.Sprintf("provider \"authika\" {\n  realm = %q\n}\n%s", realm, body)
}

func user(id, label, extra string) string {
	return fmt.Sprintf("resource \"authika_user\" \"a\" {\n  id = %q\n  label = %q\n  %s\n}\n", id, label, extra)
}

func text(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(pattern, " ", `\s+`))
}

func attribute(name, value string) resource.TestCheckFunc {
	return resource.TestCheckResourceAttr("authika_user.a", name, value)
}

func action(kind plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("authika_user.a", kind),
	}}
}

func run(t *testing.T, r realms, steps ...resource.TestStep) {
	t.Helper()
	t.Setenv(credentialEnv, testCredential)
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: r.factories(), Steps: steps})
}

func TestLifecycle(t *testing.T) {
	r := newRealms()
	client := "resource \"authika_client\" \"a\" {\n  id = \"alice\"\n  label = \"web\"\n}\n"
	run(t, r,
		resource.TestStep{Config: config("east", user("alice", "one", "")+client),
			Check: resource.ComposeTestCheckFunc(attribute("realm", "east"), attribute("enabled", "true"),
				resource.TestCheckResourceAttr("authika_client.a", "label", "web"))},
		resource.TestStep{Config: config("east", user("alice", "two", "enabled = false")+client),
			ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
			Check:            resource.ComposeTestCheckFunc(attribute("label", "two"), attribute("enabled", "false"))},
		resource.TestStep{ResourceName: "authika_user.a", ImportState: true, ImportStateId: "east/alice", ImportStateVerify: true},
		resource.TestStep{Config: config("east", user("alice", "three", "")+client),
			Check: resource.ComposeTestCheckFunc(attribute("label", "three"), attribute("enabled", "true"))},
	)
	f := r.users("east")
	if f.rows["alice"] != nil {
		t.Fatal("destroy left the user")
	}
	var writes []string
	for _, operation := range f.log {
		if operation != "read" {
			writes = append(writes, operation)
		}
	}
	// Access is withdrawn first and restored last.
	if got := strings.Join(writes, " "); got != "create disable update update enable delete" {
		t.Fatal(got)
	}
	if len(r.users("west").log) != 0 {
		t.Fatal("another realm was contacted")
	}
}

func TestCreatesDisabledRecord(t *testing.T) {
	run(t, newRealms(), resource.TestStep{Config: config("east", user("alice", "one", "enabled = false")),
		Check: attribute("enabled", "false")})
}

func TestDrift(t *testing.T) {
	r := newRealms()
	f := r.users("east")
	run(t, r,
		resource.TestStep{Config: config("east", user("alice", "one", ""))},
		resource.TestStep{
			PreConfig: func() {
				f.outside("alice", func(row *authika.Record) { row.Label, row.Enabled = "changed", false })
			},
			Config: config("east", user("alice", "one", "")), ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
			Check: resource.ComposeTestCheckFunc(attribute("label", "one"), attribute("enabled", "true")),
		},
		// A new version without other differences needs no change.
		resource.TestStep{
			PreConfig: func() { f.outside("alice", func(*authika.Record) {}) },
			Config:    config("east", user("alice", "one", "")), PlanOnly: true,
		},
		resource.TestStep{
			PreConfig: func() {
				if f.Delete(context.Background(), "alice", f.rows["alice"].Version) != nil {
					t.Fatal("delete failed")
				}
			},
			Config: config("east", user("alice", "one", "")), ConfigPlanChecks: action(plancheck.ResourceActionCreate),
			ExpectError: text("was deleted before"),
		},
	)
}

func TestConcurrentChangeIsNotOverwritten(t *testing.T) {
	r := newRealms()
	f := r.users("east")
	raced := false
	run(t, r,
		resource.TestStep{Config: config("east", user("alice", "one", ""))},
		resource.TestStep{
			// The other administrator wins between the refresh and the write.
			PreConfig: func() {
				f.fail = func(operation string) (error, bool) {
					if operation == "update" && !raced {
						raced = true
						f.rows["alice"].Label = "theirs"
						f.rows["alice"].Version = f.next()
					}
					return nil, false
				}
			},
			Config: config("east", user("alice", "two", "")), ExpectError: text("Plan again and review"),
		},
		resource.TestStep{
			PreConfig: func() {
				if f.rows["alice"].Label != "theirs" {
					t.Fatal("overwrote a concurrent change")
				}
			},
			Config: config("east", user("alice", "two", "")), Check: attribute("label", "two"),
		},
	)
}

func TestOutages(t *testing.T) {
	r := newRealms()
	f := r.users("east")
	unavailable := failure("unavailable")
	run(t, r,
		resource.TestStep{
			PreConfig:   func() { f.failing("create", unavailable, true) },
			Config:      config("east", user("alice", "one", "")),
			ExpectError: text("may exist now"),
		},
		// The answer was lost but the record exists, so it is imported.
		resource.TestStep{
			PreConfig: f.heal, Config: config("east", user("alice", "one", "")), ResourceName: "authika_user.a",
			ImportState: true, ImportStateId: "east/alice", ImportStatePersist: true,
		},
		resource.TestStep{
			PreConfig: func() { f.failing("read", unavailable, false) },
			Config:    config("east", user("alice", "one", "")), ExpectError: text("did not answer"),
		},
		// An outage during refresh must not drop the record from state.
		resource.TestStep{PreConfig: f.heal, Config: config("east", user("alice", "one", "")), PlanOnly: true},
		// The first of two writes succeeds and stays recorded.
		resource.TestStep{
			PreConfig: func() { f.failing("update", unavailable, false) },
			Config:    config("east", user("alice", "two", "enabled = false")), ExpectError: text("may have been applied"),
		},
		resource.TestStep{
			PreConfig: f.heal, Config: config("east", user("alice", "two", "enabled = false")),
			Check: resource.ComposeTestCheckFunc(attribute("label", "two"), attribute("enabled", "false")),
		},
		resource.TestStep{
			PreConfig: func() { f.failing("read", failure("denied"), false) },
			Config:    config("east", user("alice", "two", "enabled = false")), ExpectError: text("cannot change this realm"),
		},
		resource.TestStep{PreConfig: f.heal, Config: config("east", user("alice", "two", "enabled = false")), PlanOnly: true},
	)
}

func TestFailedDisableKeepsNewRecord(t *testing.T) {
	r := newRealms()
	f := r.users("east")
	run(t, r, resource.TestStep{
		PreConfig: func() { f.failing("disable", failure("unavailable"), false) },
		Config:    config("east", user("alice", "one", "enabled = false")), ExpectError: text("terraform untaint"),
	})
	// Destroying at the end of the test only works if the record was saved.
	if row, known := f.rows["alice"]; !known || row != nil {
		t.Fatal("the new record was lost from state")
	}
}

func TestRejectsInvalidInput(t *testing.T) {
	r := newRealms()
	run(t, r,
		resource.TestStep{Config: config("east", user("alice", "one", "")), ResourceName: "authika_user.a",
			ImportState: true, ImportStateId: "west/alice", ExpectError: text("Wrong realm")},
		resource.TestStep{Config: config("east", user("alice", "one", "")), ResourceName: "authika_user.a",
			ImportState: true, ImportStateId: "alice", ExpectError: text("Use REALM/ID")},
		resource.TestStep{Config: config("west", user("alice", "one", "")), ExpectError: text("belongs to another realm")},
	)
	if len(r.users("west").log) != 0 {
		t.Fatal("another realm was contacted")
	}
	t.Setenv(credentialEnv, "")
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: r.factories(), Steps: []resource.TestStep{
		{Config: config("east", user("alice", "one", "")), ExpectError: text("Missing credential")},
	}})
}

func TestStateStaysInItsRealm(t *testing.T) {
	r := newRealms()
	var wrong bool
	t.Setenv(credentialEnv, testCredential)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: r.factories(),
		Steps: []resource.TestStep{
			{Config: config("east", user("alice", "one", ""))},
			{PreConfig: func() { wrong = true; os.Setenv(credentialEnv, westCredential) },
				Config: config("west", user("alice", "one", "")), ExpectError: text("Wrong realm")},
			{PreConfig: func() { os.Setenv(credentialEnv, testCredential) },
				Config: config("east", user("alice", "one", "")), PlanOnly: true},
		},
	})
	if !wrong || len(r.users("west").log) != 0 {
		t.Fatal("state from east reached west")
	}
}

func TestSecretsStayOutOfState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TF_ACC_TEMP_DIR", dir)
	t.Setenv("TF_ACC_PERSIST_WORKING_DIR", "1")
	secret := strings.SplitN(testCredential, ":", 2)[1]
	r := newRealms()
	run(t, r,
		resource.TestStep{Config: config("east", user("alice", "one", "")), Check: func(state *terraform.State) error {
			if strings.Contains(state.String(), secret) {
				return fmt.Errorf("credential in state")
			}
			return nil
		}},
		resource.TestStep{PreConfig: func() { r.users("east").failing("update", failure("unauthorized"), false) },
			Config: config("east", user("alice", "two", "")), ExpectError: text("does not know this credential")},
		resource.TestStep{PreConfig: r.users("east").heal, Config: config("east", user("alice", "one", ""))},
	)
	var states int
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if strings.Contains(string(content), secret) {
			t.Errorf("credential in %s", filepath.Base(path))
		}
		if strings.HasSuffix(path, ".tfstate") {
			states++
		}
		return err
	})
	if err != nil || states == 0 {
		t.Fatalf("no state files checked: %v", err)
	}
}

func TestErrorsNeverContainCredential(t *testing.T) {
	ctx := context.Background()
	p := New("test")()
	var schema provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schema)
	for _, credential := range []string{"platform:" + strings.SplitN(testCredential, ":", 2)[1], westCredential, "secret-value"} {
		raw := tftypes.NewValue(schema.Schema.Type().TerraformType(ctx), map[string]tftypes.Value{
			"realm":      tftypes.NewValue(tftypes.String, "east"),
			"credential": tftypes.NewValue(tftypes.String, credential),
		})
		var resp provider.ConfigureResponse
		p.Configure(ctx, provider.ConfigureRequest{Config: tfsdk.Config{Raw: raw, Schema: schema.Schema}}, &resp)
		if !resp.Diagnostics.HasError() || resp.ResourceData != nil {
			t.Fatal("accepted a credential of another scope")
		}
		if strings.Contains(fmt.Sprint(resp.Diagnostics), credential) {
			t.Fatal("credential in error")
		}
	}
}
