// Package provider manages the users and clients of one Authika realm.
package provider

import (
	"context"
	"os"

	"github.com/authika-io/authika-go"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	Address       = "registry.terraform.io/authika-io/authika"
	credentialEnv = "AUTHIKA_CREDENTIAL"
)

// records is the part of authika.Records that the resources need.
type records interface {
	Read(ctx context.Context, id string) (authika.Record, error)
	Create(ctx context.Context, id, label string) (authika.Record, error)
	Update(ctx context.Context, id, label, version string) (authika.Record, error)
	Disable(ctx context.Context, id, version string) (authika.Record, error)
	Enable(ctx context.Context, id, version string) (authika.Record, error)
	Delete(ctx context.Context, id, version string) error
}

// directory is one realm as seen by one credential.
type directory struct {
	realm          string
	users, clients records
}

type connector func(realm, credential string) (*directory, error)

func connect(realm, credential string) (*directory, error) {
	admin, err := authika.NewAdmin(realm, credential)
	if err != nil {
		return nil, err
	}
	return &directory{realm, admin.Users(), admin.Clients()}, nil
}

type authikaProvider struct {
	version string
	connect connector
}

// New returns the factory that the plugin server expects.
func New(version string) func() provider.Provider {
	return newWith(version, connect)
}

func newWith(version string, connect connector) func() provider.Provider {
	return func() provider.Provider { return &authikaProvider{version, connect} }
}

type settings struct {
	Realm      types.String `tfsdk:"realm"`
	Credential types.String `tfsdk:"credential"`
}

func (p *authikaProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "authika"
	resp.Version = p.version
}

func (p *authikaProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the users and clients of one realm of the local Authika administration example.",
		Attributes: map[string]schema.Attribute{
			"realm": schema.StringAttribute{
				Required:    true,
				Description: "Realm that this provider manages.",
			},
			"credential": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				Description: "Realm administrator credential. Prefer the " + credentialEnv +
					" environment variable, because saved plans contain provider settings.",
			},
		},
	}
}

func (p *authikaProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config settings
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Realm.IsUnknown() || config.Credential.IsUnknown() {
		resp.Diagnostics.AddError("Unknown provider settings",
			"The realm and credential must be known before planning.")
		return
	}
	credential := config.Credential.ValueString()
	if config.Credential.IsNull() {
		credential = os.Getenv(credentialEnv)
	}
	if credential == "" {
		resp.Diagnostics.AddAttributeError(path.Root("credential"), "Missing credential",
			"Set "+credentialEnv+" to a credential of this realm.")
		return
	}
	directory, err := p.connect(config.Realm.ValueString(), credential)
	if err != nil {
		// The cause is omitted because it concerns the credential.
		resp.Diagnostics.AddError("Invalid provider settings",
			"The realm or credential is malformed, or the credential belongs to another realm "+
				"or to the platform operator.")
		return
	}
	resp.ResourceData = directory
}

func (p *authikaProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		func() resource.Resource {
			return &record{kind: "user", of: func(d *directory) records { return d.users }}
		},
		func() resource.Resource {
			return &record{kind: "client", of: func(d *directory) records { return d.clients }}
		},
	}
}

func (p *authikaProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }
