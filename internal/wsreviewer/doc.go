// Package wsreviewer holds the reviewer's tests for workspaces C1–C6
// (docs: the Circuit workspaces contract of 8 December 2026), written from
// the contract before the build. gateway.RequireTenancy is process-wide, so
// the tests for an app with workspaces (tenanted) and for an app without
// them (plain) live in packages of their own, each its own test binary.
// ownertenant is a small tenanted app whose deliberate mistake only the
// "Owner in another tenant" identity can catch (C4).
//
// The tests assume these names from the contract:
//
//	router.Options.Jar *device.Jar      the Jar a tenanted app must give
//	gateway.ErrMembersNoWorkspaceRead   C5's refusal
//	(*gateway.MembersClient).Members(ctx, tenant, group)
//	the marker cookie kit_ws, sent as __Host-kit_ws on https
package wsreviewer
