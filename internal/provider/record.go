package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/authika-io/authika-go"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// record is the user or client resource. Both have the same fields.
type record struct {
	kind  string
	of    func(*directory) records
	realm string
	api   records
}

var (
	_ resource.ResourceWithConfigure   = &record{}
	_ resource.ResourceWithImportState = &record{}
)

type model struct {
	Realm   types.String `tfsdk:"realm"`
	ID      types.String `tfsdk:"id"`
	Label   types.String `tfsdk:"label"`
	Enabled types.Bool   `tfsdk:"enabled"`
	Version types.String `tfsdk:"version"`
}

func (m *model) set(r authika.Record) {
	m.Label = types.StringValue(r.Label)
	m.Enabled = types.BoolValue(r.Enabled)
	m.Version = types.StringValue(r.Version)
}

func (r *record) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.kind
}

func (r *record) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A " + r.kind + " in the realm of the provider.",
		Attributes: map[string]schema.Attribute{
			"realm": schema.StringAttribute{
				Computed:      true,
				Description:   "Realm that holds the " + r.kind + ".",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"id": schema.StringAttribute{
				Required:      true,
				Description:   "Permanent ID. A deleted ID stays reserved and cannot be created again.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"label": schema.StringAttribute{
				Required:    true,
				Description: "Lowercase label.",
			},
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether the " + r.kind + " is active. Defaults to true.",
			},
			"version": schema.StringAttribute{
				Computed:    true,
				Description: "Server version that guards the next change.",
			},
		},
	}
}

func (r *record) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	directory, ok := req.ProviderData.(*directory)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", "This is a bug in the provider.")
		return
	}
	r.realm, r.api = directory.realm, r.of(directory)
}

// owns stops a provider for one realm from touching state of another realm.
func (r *record) owns(state model, diags *diag.Diagnostics) bool {
	if state.Realm.ValueString() == r.realm {
		return true
	}
	diags.AddError("Wrong realm", fmt.Sprintf(
		"This %s belongs to realm %q, but the provider manages %q. Use a separate state for each realm.",
		r.kind, state.Realm.ValueString(), r.realm))
	return false
}

func code(err error) string {
	var failure *authika.AdminError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

// fail explains an error. It names the record and never the credential.
func (r *record) fail(diags *diag.Diagnostics, action, id string, err error) {
	var hint string
	switch code(err) {
	case "invalid":
		hint = "The ID and label must be lowercase letters, digits and inner hyphens, at most 63 characters."
	case "unauthorized":
		hint = "The server does not know this credential."
	case "denied":
		hint = "The credential cannot change this realm, or the realm is disabled."
	case "not_found":
		hint = "The record or its realm no longer exists."
	case "conflict":
		hint = "Someone else changed the record since the last refresh. Plan again and review the difference."
		if action == "create" {
			hint = "The ID is in use or was deleted before. Import a record that exists, or choose another ID."
		}
	case "invalid_response":
		hint = "The server answered in an unexpected format."
	default:
		// Covers unavailable, cancellation and deadlines.
		hint = "The server did not answer. "
		switch action {
		case "read":
			hint += "Try again later."
		case "create":
			hint += "The record may exist now. Check it and import it before you apply again."
		default:
			hint += "The change may have been applied. Plan again to compare."
		}
	}
	diags.AddError(fmt.Sprintf("Could not %s %s %q", action, r.kind, id), hint)
}

func (r *record) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, enabled := plan.ID.ValueString(), plan.Enabled.ValueBool()
	current, err := r.api.Create(ctx, id, plan.Label.ValueString())
	if err != nil {
		r.fail(&resp.Diagnostics, "create", id, err)
		return
	}
	plan.Realm = types.StringValue(r.realm)
	plan.set(current)
	// Save now, so that a failure below cannot lose the new record.
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
	if enabled || resp.Diagnostics.HasError() {
		return
	}
	current, err = r.api.Disable(ctx, id, current.Version)
	if err != nil {
		r.fail(&resp.Diagnostics, "disable", id, err)
		resp.Diagnostics.AddError("New "+r.kind+" may still be enabled",
			"The record was created, and Terraform marked it for replacement. Its ID cannot be created "+
				"twice, so run terraform untaint on this resource before you apply again.")
		return
	}
	plan.set(current)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *record) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.owns(state, &resp.Diagnostics) {
		return
	}
	current, err := r.api.Read(ctx, state.ID.ValueString())
	if code(err) == "not_found" {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		r.fail(&resp.Diagnostics, "read", state.ID.ValueString(), err)
		return
	}
	state.set(current)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *record) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.owns(state, &resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	apply := func(action string, change func(version string) (authika.Record, error)) bool {
		// The version from the plan makes an unreviewed change on the server a conflict.
		current, err := change(state.Version.ValueString())
		if err != nil {
			r.fail(&resp.Diagnostics, action, id, err)
			return false
		}
		state.set(current)
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return !resp.Diagnostics.HasError()
	}
	disabling := state.Enabled.ValueBool() && !plan.Enabled.ValueBool()
	// Withdraw access first and restore it last.
	if disabling && !apply("disable", func(version string) (authika.Record, error) {
		return r.api.Disable(ctx, id, version)
	}) {
		return
	}
	if label := plan.Label.ValueString(); label != state.Label.ValueString() &&
		!apply("update", func(version string) (authika.Record, error) {
			return r.api.Update(ctx, id, label, version)
		}) {
		return
	}
	if plan.Enabled.ValueBool() && !state.Enabled.ValueBool() {
		apply("enable", func(version string) (authika.Record, error) {
			return r.api.Enable(ctx, id, version)
		})
	}
}

func (r *record) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !r.owns(state, &resp.Diagnostics) {
		return
	}
	id := state.ID.ValueString()
	if err := r.api.Delete(ctx, id, state.Version.ValueString()); err != nil && code(err) != "not_found" {
		r.fail(&resp.Diagnostics, "delete", id, err)
	}
}

// ImportState expects REALM/ID, so that an import into the wrong realm fails.
func (r *record) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	realm, id, ok := strings.Cut(req.ID, "/")
	if !ok || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID", "Use REALM/ID, for example east/alice.")
		return
	}
	if !r.owns(model{Realm: types.StringValue(realm)}, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("realm"), realm)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}
