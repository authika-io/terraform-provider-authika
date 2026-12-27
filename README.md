# Authika Terraform provider

This pre-release provider manages the users and clients of one realm in the
[Authika administration example](https://github.com/authika-io/authika/blob/main/docs/m1-admin.md).
That example runs on your own machine at `127.0.0.1:8082` with fictional data.
It is the only server that the provider can reach, and the provider is not
published in any registry. Request a human security review before you connect
it to anything else. It implements
[#237](https://github.com/authika-io/authika/issues/237).

## Use a local build

You need Go 1.27 and Terraform 1.x. Build the provider and tell Terraform where it is:

```sh
go build -o "$HOME/authika-provider/" .
cat > "$HOME/authika-provider/dev.tfrc" <<EOF
provider_installation {
  dev_overrides { "authika-io/authika" = "$HOME/authika-provider" }
  direct {}
}
EOF
export TF_CLI_CONFIG_FILE="$HOME/authika-provider/dev.tfrc"
```

Start the administration example. Read the `east-admin` line of its private
credential file into the `AUTHIKA_CREDENTIAL` environment variable without
leaving it in your shell history:

```sh
AUTHIKA_CREDENTIAL=$(grep '^east-admin:' "$directory/credentials") && export AUTHIKA_CREDENTIAL
```

```hcl
terraform {
  required_providers {
    authika = { source = "authika-io/authika" }
  }
}

provider "authika" {
  realm = "east"
}

resource "authika_user" "alice" {
  id    = "alice"
  label = "demo"
}

resource "authika_client" "web" {
  id      = "web"
  label   = "web"
  enabled = false
}
```

With a development override, skip `terraform init` and run `terraform plan`.

## Resources

`authika_user` and `authika_client` have the same fields.

| Field | Meaning |
|---|---|
| `id` | Required and permanent. Changing it replaces the record. |
| `label` | Required lowercase label |
| `enabled` | Optional, true by default |
| `realm` | Read only. Realm that holds the record |
| `version` | Read only. Guards the next change |

Import an existing record with its realm:

```sh
terraform import authika_user.alice east/alice
```

## Behavior to know about

- **One realm per state.** The provider refuses state or imports of another
  realm, credentials of another realm and the platform operator credential.
- **Changes by others.** A refresh shows them as a difference. A change made
  after your plan stops the apply with a conflict and is not overwritten.
- **Deleted IDs stay reserved.** The server never accepts the same ID twice.
  Destroying or replacing a record is final, so consider
  `lifecycle { prevent_destroy = true }`.
- **Lost answers.** Writes are sent once. If the server does not answer a
  create, check whether the record exists and import it. Other changes are
  compared at the next plan. An outage never removes a record from state.
- **New disabled records** are created and then disabled in a second request,
  so they are enabled for a moment. If the second request fails, Terraform
  marks the record for replacement. Run `terraform untaint` first, because the
  ID cannot be created again.
- **Secrets.** State never contains the credential. A saved plan can contain
  provider settings, so use the environment variable instead of the
  `credential` setting. State does contain user IDs, so protect it.

## Tests

```sh
go vet ./...
TF_ACC_TERRAFORM_PATH=$(command -v terraform) go test ./...
```

The tests drive the real Terraform program against an in-memory realm. They
cover drift, import, conflicting changes, outages, denied access, realm
separation and secrets. Set `AUTHIKA_ADMIN_EXAMPLE` to the built administration
example to add the live test, as the workflow does.
