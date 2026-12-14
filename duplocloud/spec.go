package duplocloud

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// all:specs embeds the directory (including the .gitkeep) so the provider still
// compiles when no resource specs are present yet — e.g. on the framework-only
// branch. loadResourceSpecs filters to *.json files.
//
//go:embed all:specs
var specFS embed.FS

// ResourceSpec is the data-driven description of a Terraform resource.
// One JSON file under specs/ produces one fully-functional resource — adding a
// resource requires no Go code, only a new spec file (the boto3 model).
type ResourceSpec struct {
	// Name is the resource type suffix, e.g. "foo" yields "duploai_foo".
	Name string `json:"name"`
	// Description is shown in generated docs and the schema.
	Description string `json:"description"`

	// IDPath is the dot-path into the create/read response that yields the
	// backend-assigned object id, e.g. "id".
	IDPath string `json:"idPath"`

	// Endpoint configures the API URIs and HTTP verbs for all CRUD operations.
	// It replaces the per-resource Go files in duplosdk/ — one spec file is all
	// that is needed to add a new resource.
	Endpoint EndpointSpec `json:"endpoint"`

	// Attributes describes every schema attribute.
	Attributes []AttributeSpec `json:"attributes"`

	// RequestConstants are fixed fields injected into every request body —
	// envelope/discriminator values the API requires that are not schema
	// attributes.
	RequestConstants []ConstantField `json:"requestConstants,omitempty"`

	// CreateConstants / UpdateConstants inject fixed fields into the POST
	// (create) or PUT (update) body only. Each overrides RequestConstants for
	// its verb when both set the same path.
	CreateConstants []ConstantField `json:"createConstants,omitempty"`
	UpdateConstants []ConstantField `json:"updateConstants,omitempty"`

	// ResendCreatePathsOnUpdate makes the PUT body carry each attribute's CREATE
	// path in addition to its update path, with the same value. Set it for a
	// backend that REBUILDS its stored document from the request body, where a
	// field the body omits is dropped or reset to a type default.
	//
	// The pattern it exists for: an API whose update body is a delta envelope
	// (spec.updateRequest.*) applied against the stored record, while the record
	// itself is replaced by the body's spec.*. Send only the envelope and the
	// backend keeps the fields it recognises as CHANGED, but resets the rest to
	// their type defaults — Azure Managed Redis silently reset a non-default
	// eviction_policy to NoEviction on any unrelated update, after which the
	// stored value no longer matched the live cloud resource. Sending both is what
	// the platform's own console does.
	//
	// createOnly attributes are still skipped on update: they opt out explicitly,
	// and a field the API refuses on update must not reappear because of this flag.
	ResendCreatePathsOnUpdate bool `json:"resendCreatePathsOnUpdate,omitempty"`

	// RequiredIf declares conditional-required rules evaluated at plan time.
	RequiredIf []RequiredIfRule `json:"requiredIf,omitempty"`

	// ConflictsWith declares mutually-exclusive attribute groups: within each
	// group at most one attribute may be set. Enforced at plan time, e.g.
	// [["snapshot_name", "snapshot_arns"]].
	ConflictsWith [][]string `json:"conflictsWith,omitempty"`

	// ConflictsWithDeferUnknown makes conflictsWith skip an attribute whose
	// whole value is unknown at validation time (e.g. a conditional expression
	// that may resolve to null) instead of counting it as set. Terraform
	// validates again once the value is known, so a real conflict is still
	// reported then; the cost is that a value unknown through the whole plan
	// (resolved only at apply) is not checked. Default false keeps the
	// conservative "unknown counts as set" behaviour.
	ConflictsWithDeferUnknown bool `json:"conflictsWithDeferUnknown,omitempty"`

	// InvalidWhen declares combinations the API rejects, so the config fails at
	// plan time with an explanation instead of at apply time with a cloud error.
	// Each rule fires when ALL of its conditions hold.
	//
	// Use it for the cross-field rules RequiredIf and ConflictsWith cannot express:
	// numeric bounds, comparisons between two attributes, and rules between leaves
	// of the same object — e.g. an autoscaler whose max must not be below its min,
	// or an upgrade policy where at most one of two settings may be active.
	// Conditions may address a nested leaf by dot-path ("upgrade_settings.max_surge_type").
	InvalidWhen []InvalidWhenRule `json:"invalidWhen,omitempty"`

	// Waiter, when present, makes Create/Update poll until the resource
	// reaches a terminal state.
	Waiter *WaiterSpec `json:"waiter,omitempty"`

	// ReadAfterWrite, when true and there is no Waiter, makes Create/Update
	// issue a follow-up GET and build state from that read response rather than
	// from the POST/PUT response. Use it when the write response differs from the
	// canonical read — e.g. the API encrypts a field on save (so the create
	// response carries ciphertext) but decrypts it on read. Without this, such a
	// field trips Terraform's "inconsistent result after apply". (Waiter resources
	// already read back via polling, so this is ignored when a Waiter is set.)
	ReadAfterWrite bool `json:"readAfterWrite,omitempty"`

	// UpdateAfterCreate, when true, makes Create issue a follow-up update (PUT)
	// once the resource is ready. Use for backends that apply a subset of fields
	// only on the update path, never on create — e.g. Azure storage account data
	// protection is applied by UpdateInCloud (spec.updateRequest.*) but not by
	// CreateInCloud, so without this pass those fields are persisted but never
	// pushed to the cloud (and no later diff triggers an update). The follow-up
	// carries the full update body (bodyFromRaw verb=update), so it is idempotent
	// for fields the create already applied.
	UpdateAfterCreate bool `json:"updateAfterCreate,omitempty"`

	// Association, when set, makes this a pure link between two existing objects
	// rather than an object of its own — e.g. attaching a scope to a workspace via
	// POST/DELETE .../workspaces/{workspace_id}/scopes/{scope_id}. Such endpoints
	// carry both ids in the path, take no request body, return no content, and
	// offer no GET for the link itself, so the standard CRUD shape does not fit:
	//
	//   - create  POSTs the resolved uriBase and ignores the empty response
	//   - delete  DELETEs the same path (no "/{id}" suffix is appended)
	//   - read    GETs Association.ReadPath (the parent) and reports the link as
	//             present only while MemberAttribute's value appears in the list at
	//             MemberPath — so detaching it out of band shows up as drift
	//             instead of being invisible
	//   - id      is the path parameters joined, e.g. "<workspace_id>/<scope_id>",
	//             which is also the import id
	//
	// Every attribute of an association resource is a path parameter and must be
	// required + forceNew: there is nothing to update in place, and changing
	// either end means a different link.
	Association *AssociationSpec `json:"association,omitempty"`

	// IDRequestPath, when set, writes the resource's backend object id into the
	// UPDATE (PUT) body at this dot-path — normally "id". Use for APIs that
	// validate a full-document update against the id carried in the BODY rather
	// than the one in the route.
	//
	// DuploAI's admin entity endpoints are such an API: the update path fetches
	// the existing record by route id but validates the deserialized body, and
	// Entity.Id self-generates a fresh ObjectId when the body omits it. A
	// uniqueness check that self-excludes by body id therefore excludes nothing,
	// and the record collides with itself — e.g. updating a workspace fails with
	// "ShortName 'X' is already used by workspace 'Y'" where Y IS the workspace
	// being updated. The console sends the id in the body, so it never sees this;
	// this flag makes the provider match.
	//
	// Never sent on create — the backend assigns the id there.
	IDRequestPath string `json:"idRequestPath,omitempty"`

	// MergeUpdateIntoCurrent makes every update read the current record and
	// send it back with the update body overlaid (each attribute the body sets
	// replaces its path as a whole, so a key removed from a map is removed; a
	// settable attribute planned null is removed; only unmodelled containers
	// are merged key by key),
	// instead of sending the body alone. For backends whose update REPLACES the
	// stored record with the request (GenericService -> ReplaceOne): a body-only
	// PUT drops everything Terraform doesn't model — status, the ticket link,
	// result, backend-set spec fields. On skill-provisioned resources (network,
	// cluster, resource group, ...) that reset status to New and re-ran
	// first-time provisioning on ANY update, even description-only; on AWS
	// networks the agent then blocked for a human. The merged record is what the
	// UI sends back. Don't combine with spec.updateRequest-style delta updates: a
	// stale delta from the stored record would be re-sent.
	MergeUpdateIntoCurrent bool `json:"mergeUpdateIntoCurrent,omitempty"`

	// SchemaVersion is the resource schema's version (default 0). Bump it, and
	// add a StateUpgrades step from the previous version, whenever a change
	// alters how an attribute is STORED: a type change (string -> number), a
	// rename, a removal. The Plugin Framework reads prior state strictly against
	// the current schema, so without an upgrader such a change makes every
	// existing state unreadable. Changes that keep the stored form (adding an
	// attribute, list -> set) need no bump. Upgrades are one-way: an older
	// provider cannot read state written at a newer version.
	SchemaVersion int64 `json:"schemaVersion,omitempty"`

	// StateUpgrades lists the steps that move stored state between versions,
	// applied in order to every top-level attribute map from the state's own
	// version up to SchemaVersion. See StateUpgradeStep.
	StateUpgrades []StateUpgradeStep `json:"stateUpgrades,omitempty"`

	// Ephemeral also registers the spec's data source as an ephemeral resource
	// (`ephemeral "duploai_<name>"`, Terraform 1.10+) that reads the same values
	// but is never stored in plan or state. For short-lived secrets such as
	// k8s_credentials' token. Requires dataSource or dataSourceOnly; the data
	// source stays, so existing configs are unaffected.
	Ephemeral bool `json:"ephemeral,omitempty"`

	// DataSource, when true, registers a read-only data source (data.duploai_<name>)
	// from this spec in addition to the managed resource. The data source schema is
	// derived automatically: path-parameter attributes stay Required, all other
	// readable attributes become Computed, and write-only attributes (those with no
	// apiPath/responsePath) are excluded entirely.
	DataSource bool `json:"dataSource,omitempty"`

	// LookupAttribute renames the engine-injected data source lookup key, which
	// defaults to "id". Use it when the value the API looks the object up by is
	// not the object's own id and calling it "id" would mislead — e.g.
	// k8s_credentials is fetched by the cluster's KUBERNETES SCOPE id, and a user
	// who passes the cluster id (the obvious reading of "id") gets a 400.
	//
	// Data sources only; the managed resource's composite "id" is unaffected.
	LookupAttribute string `json:"lookupAttribute,omitempty"`

	// LookupDescription overrides the description of the lookup attribute. The
	// default ("ID of the object to look up.") says nothing about WHICH id, which
	// is exactly the ambiguity LookupAttribute exists to remove.
	LookupDescription string `json:"lookupDescription,omitempty"`

	// DataSourceOnly, when true, registers ONLY a read-only data source
	// (data.duploai_<name>) from this spec — no managed resource is registered.
	// Use this for APIs that are purely read-only and have no create/update/delete
	// operations. Implies DataSource semantics; DataSource need not also be set.
	DataSourceOnly bool `json:"dataSourceOnly,omitempty"`

	// AlternateReadEndpoints lets a data source (and its ephemeral twin) read
	// from a different route when a given input is set. Entries are checked in
	// order; the first whose whenSet attribute is known and non-null in config
	// replaces endpoint.uriBase and endpoint.read for that read. When none
	// matches the primary endpoint is used unchanged. Placeholders other than
	// {id} must name declared string attributes; on the data source they are
	// Optional inputs echoed into state as configured. Requires dataSource or
	// dataSourceOnly. E.g. k8s_credentials uses the user-scoped jitAccess route
	// when workspace_id is set and the admin route otherwise.
	AlternateReadEndpoints []AlternateReadEndpointSpec `json:"alternateReadEndpoints,omitempty"`

	// SingleIntentUpdate configures the "one update intent per call" flow used by
	// APIs (e.g. AWS MSK) that accept a single discrete update at a time —
	// identified by a discriminator field plus one target value — and require the
	// resource to reach a ready state between updates. When set, attributes that
	// declare an UpdateIntent are mutated in place: for each changed one the engine
	// waits for the ready state, issues a PUT carrying only the discriminator and
	// that attribute's target value, then waits for the ready state again before
	// the next. Attributes without an UpdateIntent should be forceNew/createOnly.
	SingleIntentUpdate *SingleIntentUpdateSpec `json:"singleIntentUpdate,omitempty"`
}

// AssociationSpec configures a link-only resource: how to tell whether the link
// still exists, given that the API offers no GET for the link itself.
type AssociationSpec struct {
	// ReadPath is the absolute path of the object that owns the list of links,
	// with the same {placeholder} path parameters as the endpoint's uriBase —
	// e.g. "/v1/aiservicedesk/admin/data/workspaces/{workspace_id}". It is NOT
	// appended to uriBase; the parent usually sits above it.
	ReadPath string `json:"readPath"`

	// MemberPath is the dot-path, within the ReadPath response, of the list the
	// link appears in — e.g. "scopeIds".
	MemberPath string `json:"memberPath"`

	// MemberAttribute names the schema attribute whose value is looked for in
	// that list — e.g. "scope_id". When it is absent, the link is gone and the
	// resource is removed from state so the next plan recreates it.
	MemberAttribute string `json:"memberAttribute"`
}

// SingleIntentUpdateSpec configures resource-level single-intent updates.
type SingleIntentUpdateSpec struct {
	// DiscriminatorPath is the request body dot-path that names which update is
	// being performed, e.g. "spec.updateRequest.updateType".
	DiscriminatorPath string `json:"discriminatorPath"`
	// ReadyPath is the read-response dot-path whose value must equal ReadyState
	// before and after each update, e.g. "result.cloudDetails.state".
	ReadyPath string `json:"readyPath"`
	// ReadyState is the terminal-ready value at ReadyPath, e.g. "ACTIVE".
	ReadyState string `json:"readyState"`
	// ReadyFailureStates maps values at ReadyPath that mean the update failed (so
	// the wait aborts immediately instead of polling to timeout) to a reason,
	// e.g. {"FAILED": "cluster entered a FAILED state"}.
	ReadyFailureStates map[string]string `json:"readyFailureStates,omitempty"`
}

// UpdateIntentSpec maps one mutable attribute to a single-intent update: when the
// attribute changes, the engine sends DiscriminatorValue at the resource's
// DiscriminatorPath and the new value at ValuePath.
type UpdateIntentSpec struct {
	// DiscriminatorValue is the discriminator value for this attribute's update,
	// e.g. "BrokerCount".
	DiscriminatorValue string `json:"discriminatorValue"`
	// ValuePath is the request body dot-path the new value is written to,
	// e.g. "spec.updateRequest.targetNumberOfBrokerNodes".
	ValuePath string `json:"valuePath"`
}

// OperationSpec overrides the HTTP verb and/or path for one CRUD operation.
// Both fields default to the operation's conventional REST value when omitted.
type OperationSpec struct {
	Verb string `json:"verb,omitempty"`
	Path string `json:"path,omitempty"`

	// SkipWhen applies to the deprovision operation only: when all listed
	// conditions match the prior state (logical AND), the engine skips the
	// pre-delete deprovision step and issues the delete directly. Use for modes
	// with no cloud infrastructure to tear down (e.g. cloud=K8S_ONLY, which
	// registers an existing cluster and provisions nothing). Ignored on
	// create/read/update/delete.
	SkipWhen []RequiredIfCondition `json:"skipWhen,omitempty"`
}

// EndpointSpec configures the API URIs and HTTP verbs for a resource's CRUD
// operations. It lives in the spec JSON alongside the Terraform schema so that
// adding a new resource requires only one file.
type EndpointSpec struct {
	// UriBase is required. Common path prefix for all operations with
	// {placeholder} tokens for path parameters, e.g.
	//   /v1/aiservicedesk/user/data/workspaces/{workspace_id}/environment/Plans
	UriBase string `json:"uriBase"`

	// Immutable marks resources that have no in-place Update operation.
	// Any change to a non-computed attribute forces resource replacement.
	// Defaults to false (standard PUT /{id} update).
	Immutable bool `json:"immutable,omitempty"`

	// Create/Read/Update/Delete override the default verb and path for each
	// operation. Leave nil to use the REST conventions (POST/"", GET/PUT/DELETE /{id}).
	Create *OperationSpec `json:"create,omitempty"`
	Read   *OperationSpec `json:"read,omitempty"`
	Update *OperationSpec `json:"update,omitempty"`
	Delete *OperationSpec `json:"delete,omitempty"`

	// Deprovision, when non-nil, adds a pre-delete teardown step.
	// Defaults to POST /{id}/deprovision; set verb/path only to override.
	Deprovision *OperationSpec `json:"deprovision,omitempty"`

	// ReadFromList makes the read leg GET the COLLECTION at UriBase and select the
	// element whose IDPath value equals the object id, instead of GETting
	// UriBase/{id}. Use for a sub-collection the API only exposes as a whole:
	// .../kms-keys serves GET (list) and POST, while .../kms-keys/{id} serves only
	// DELETE, so the conventional read gets 405 Method Not Allowed and every plan
	// after the first fails. The list already carries each element in full, so no
	// extra call and no server-side filtering are needed.
	//
	// An element that is no longer in the list is treated as gone: the resource
	// leaves state and the next plan recreates it, matching what a 404 on a
	// conventional read would do.
	ReadFromList bool `json:"readFromList,omitempty"`

	// ReadListPath names the dot-path, inside the collection response, of the
	// array ReadFromList selects from. Leave empty when the response body IS the
	// array (the KMS registries). Set it for a wrapped collection —
	// security-group ingress answers {"ownSecurityGroupId":…,"rules":[…]}, so the
	// elements are at "rules". Requires ReadFromList.
	ReadListPath string `json:"readListPath,omitempty"`

	// CreateReturnsList marks an endpoint whose create response is a JSON array
	// rather than the created object, so the engine takes the sole element as the
	// created object. One security-group ingress request carrying several CIDRs
	// becomes several AWS rules, each with its own id, so the API answers with a
	// list even for a single source. A spec using this must constrain its request
	// to produce exactly one element — one source per resource, enforced with
	// conflictsWith — because state can track only one id. An empty response is
	// an error; extra elements are ignored with a warning.
	//
	// Unlike the read side, this has no envelope counterpart: the create response
	// must be a bare array, because there is no createListPath to unwrap one. The
	// two halves of a route can therefore differ in what they tolerate, and today
	// they do — the security-group ingress routes answer their POST with a bare
	// array while their GET wraps the elements under "rules", which is why
	// creating rules always worked while reading them failed until the read side
	// learned ReadListPath. If a future route wraps its create response, expect
	// the same "cannot unmarshal object into Go struct field
	// apiResponse[[]map[string]interface {}].data" on create, and add the
	// unwrapping to createFromList rather than re-diagnosing it: the knob is
	// deliberately absent while nothing needs it.
	CreateReturnsList bool `json:"createReturnsList,omitempty"`

	// NotFoundResponses declares error responses, other than 404, that this API
	// uses to say "the object does not exist". Refresh treats a match as gone
	// (the resource leaves state) and delete/deprovision treat it as already
	// deleted; create and update never reinterpret an error. Each rule needs a
	// 4xx status other than 404 and a messagePattern (a Go regexp matched against
	// the error body's message), so one backend quirk never turns a whole status
	// class into "gone". Example: the Key Vault secret API answers 400
	// "Secret '<n>' was not found in Key Vault '<v>'" for a deleted secret.
	NotFoundResponses []NotFoundResponseSpec `json:"notFoundResponses,omitempty"`
}

// NotFoundResponseSpec is one EndpointSpec.NotFoundResponses rule.
type NotFoundResponseSpec struct {
	Status         int    `json:"status"`
	MessagePattern string `json:"messagePattern"`
}

// AlternateReadEndpointSpec is one ResourceSpec.AlternateReadEndpoints entry.
type AlternateReadEndpointSpec struct {
	WhenSet string         `json:"whenSet"`
	UriBase string         `json:"uriBase"`
	Read    *OperationSpec `json:"read,omitempty"`
}

// alternateReadEndpoint is a built AlternateReadEndpointSpec.
type alternateReadEndpoint struct {
	whenSet  string
	endpoint duplosdk.Endpoint
	params   []string // placeholders in uriBase + read.path, excluding {id}
}

var specPathParamRe = regexp.MustCompile(`\{(\w+)\}`)

// placeholders returns the {name} tokens of tmpl other than {id}, in order.
func placeholders(tmpl string) []string {
	var out []string
	for _, m := range specPathParamRe.FindAllStringSubmatch(tmpl, -1) {
		if m[1] != "id" {
			out = append(out, m[1])
		}
	}
	return out
}

// buildAlternateReadEndpoints derives each alternate read endpoint from the
// primary one, replacing only uriBase and read so every other setting
// (not-found rules, sensitive paths) carries over.
func (s *ResourceSpec) buildAlternateReadEndpoints(primary duplosdk.Endpoint) []alternateReadEndpoint {
	out := make([]alternateReadEndpoint, 0, len(s.AlternateReadEndpoints))
	for _, a := range s.AlternateReadEndpoints {
		ep := primary
		ep.UriBase = a.UriBase
		ep.Read = duplosdk.Operation{}
		if a.Read != nil {
			ep.Read = duplosdk.Operation{Verb: a.Read.Verb, Path: a.Read.Path}
		}
		out = append(out, alternateReadEndpoint{
			whenSet:  a.WhenSet,
			endpoint: ep,
			params:   placeholders(a.UriBase + ep.Read.Path),
		})
	}
	return out
}

func (s *ResourceSpec) validateAlternateReadEndpoints() error {
	if len(s.AlternateReadEndpoints) == 0 {
		return nil
	}
	if !s.DataSource && !s.DataSourceOnly {
		return fmt.Errorf("alternateReadEndpoints requires dataSource or dataSourceOnly")
	}
	for i, a := range s.AlternateReadEndpoints {
		if a.WhenSet == "" || s.attr(a.WhenSet) == nil {
			return fmt.Errorf("alternateReadEndpoints[%d]: whenSet references unknown attribute %q", i, a.WhenSet)
		}
		if s.attr(a.WhenSet).Type != "string" {
			return fmt.Errorf("alternateReadEndpoints[%d]: whenSet attribute %q must be a string", i, a.WhenSet)
		}
		if a.UriBase == "" {
			return fmt.Errorf("alternateReadEndpoints[%d]: uriBase is required", i)
		}
		if a.Read == nil || a.Read.Path == "" {
			return fmt.Errorf("alternateReadEndpoints[%d]: read with a path is required", i)
		}
		if err := s.checkPathParams(placeholders(a.UriBase + a.Read.Path)); err != nil {
			return fmt.Errorf("alternateReadEndpoints[%d]: %w", i, err)
		}
	}
	return nil
}

// BuildEndpoint converts this spec's EndpointSpec into a duplosdk.Endpoint
// ready for use by the dynamic resource engine.
func (s *ResourceSpec) BuildEndpoint() (duplosdk.Endpoint, error) {
	ep := s.Endpoint
	if ep.UriBase == "" {
		return duplosdk.Endpoint{}, fmt.Errorf("endpoint.uriBase is required")
	}
	result := duplosdk.Endpoint{UriBase: ep.UriBase}
	if s.Association != nil {
		// The link has no object id, so nothing may be appended to the path: the
		// delete call targets uriBase itself.
		result.NoItemPath = true
	}
	if ep.Create != nil {
		result.Create = duplosdk.Operation{Verb: ep.Create.Verb, Path: ep.Create.Path}
	}
	if ep.Read != nil {
		result.Read = duplosdk.Operation{Verb: ep.Read.Verb, Path: ep.Read.Path}
	}
	if !ep.Immutable && s.Association == nil {
		// Endpoint.HasUpdate() checks Update != Operation{}, so the value must
		// be non-zero. Start with the REST convention and apply any overrides.
		update := duplosdk.Operation{Verb: "PUT", Path: "/{id}"}
		if ep.Update != nil {
			if ep.Update.Verb != "" {
				update.Verb = ep.Update.Verb
			}
			if ep.Update.Path != "" {
				update.Path = ep.Update.Path
			}
		}
		result.Update = update
	}
	if ep.Delete != nil {
		result.Delete = duplosdk.Operation{Verb: ep.Delete.Verb, Path: ep.Delete.Path}
	}
	if ep.Deprovision != nil {
		path := ep.Deprovision.Path
		if path == "" {
			path = "/{id}/deprovision"
		}
		verb := ep.Deprovision.Verb
		if verb == "" {
			verb = "POST"
		}
		result.Deprovision = duplosdk.Operation{Verb: verb, Path: path}
	}
	result.SensitivePaths = s.sensitiveBodyPaths()
	for i, rule := range ep.NotFoundResponses {
		if rule.Status < 400 || rule.Status > 499 || rule.Status == 404 {
			return duplosdk.Endpoint{}, fmt.Errorf("endpoint.notFoundResponses[%d]: status %d must be a 4xx other than 404 (404 is always not-found)", i, rule.Status)
		}
		if rule.MessagePattern == "" {
			return duplosdk.Endpoint{}, fmt.Errorf("endpoint.notFoundResponses[%d]: messagePattern is required, so a whole status is never treated as not-found", i)
		}
		re, err := regexp.Compile(rule.MessagePattern)
		if err != nil {
			return duplosdk.Endpoint{}, fmt.Errorf("endpoint.notFoundResponses[%d]: invalid messagePattern: %w", i, err)
		}
		result.NotFoundResponses = append(result.NotFoundResponses, duplosdk.NotFoundResponse{Status: rule.Status, Message: re})
	}
	return result, nil
}

// sensitiveBodyPaths lists every request and response path of the top-level
// Sensitive attributes, so the client redacts them from logged bodies even
// when the API key name gives no hint (Key Vault's "value").
func (s *ResourceSpec) sensitiveBodyPaths() []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range s.Attributes {
		if !a.Sensitive {
			continue
		}
		paths := append([]string{a.effectiveCreatePath(), a.effectiveUpdatePath()}, a.responsePathList()...)
		for _, p := range append(paths, a.DataSourceResponsePaths...) {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// AttributeSpec describes one schema attribute and how it maps to the API.
type AttributeSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`

	// Deprecated, when set, marks the attribute deprecated: the message is wired
	// to the framework's DeprecationMessage and shown as a warning whenever the
	// attribute is set in config. Use when renaming an attribute — keep the old
	// one with a deprecation message pointing at the replacement.
	Deprecated string `json:"deprecated,omitempty"`

	// Type is one of: string, bool, int, list(string).
	Type string `json:"type"`

	Required  bool `json:"required,omitempty"`
	Optional  bool `json:"optional,omitempty"`
	Computed  bool `json:"computed,omitempty"`
	Sensitive bool `json:"sensitive,omitempty"`

	// ForceNew marks the attribute as RequiresReplace.
	ForceNew bool `json:"forceNew,omitempty"`

	// ImmutableOnceTrue, for a bool attribute, rejects a true → false change at
	// PLAN time. Use for one-way switches the cloud refuses to reverse, e.g. Azure
	// Key Vault purge protection: once enabled the vault must be recreated to turn
	// it off, and without this the config plans cleanly and only fails deep in the
	// apply with the provider's own error.
	//
	// It errors rather than silently keeping the old value: the plugin framework
	// has no diff suppression, and a plan modifier that returned a value differing
	// from a set config value would make Terraform reject the plan outright
	// ("planned value ... does not match config value ..."). Users who want the
	// drift ignored can say so themselves with lifecycle.ignore_changes.
	ImmutableOnceTrue bool `json:"immutableOnceTrue,omitempty"`

	// Stable marks a computed-only attribute (Computed but not Optional or
	// ForceNew) whose value is assigned once at creation and never changes
	// afterward — e.g. the resource's own database ID, or a cloud identifier
	// like a stack ID or security group ID. Without this flag, computed-only
	// attributes are deliberately left out of UseStateForUnknown (see
	// useStateForUnknown in typesystem.go) because most of them — status,
	// load_balancer, etc. — legitimately change between applies and must stay
	// recomputed. Stable opts a specific attribute back into preserving its
	// prior value, so it does not spuriously show "(known after apply)" (and
	// ripple into dependent resources) every time an unrelated attribute on
	// the same resource changes. Only a non-null prior value is kept
	// (UseNonNullStateForUnknown, see preserveNonNullOnly): a null means a
	// read missed the value, and the next apply should fill it in.
	Stable bool `json:"stable,omitempty"`

	// ImportAdoptsConfig, on a forceNew attribute the API never returns (so no
	// read path can fill it), replaces the resource only when the prior value is
	// set. After `terraform import` such a value is null; with this flag the
	// configured value is adopted as an in-place, state-only change instead of
	// replacing the resource just imported. The window lasts until the first
	// apply that changes the resource (a plan with no changes runs no update, so
	// the import mark stays). A change from a known value still replaces it.
	// Only valid on forceNew string, int, bool, list or
	// map(string) attributes; a map also adopts from an empty prior value, which
	// is what a filterResponseKeys ["*"] map reads as after an import.
	ImportAdoptsConfig bool `json:"importAdoptsConfig,omitempty"`

	// StableUnlessChanged, on a computed-only string, list or set attribute,
	// names the top-level inputs that can change it. The prior value is kept in
	// the plan unless one of them changes (or is unknown) in the same plan — a
	// conditional Stable. Use it for an output a dependent may wire into a
	// force-new argument (subnet IDs, security group IDs, broker strings) that a
	// few inputs can legitimately change, so plain Stable would fail the apply
	// as an inconsistent result. List every input that can change the value: a
	// missed one makes that update fail with "inconsistent result".
	StableUnlessChanged []string `json:"stableUnlessChanged,omitempty"`

	// UpdateOnlyIfChanged leaves the attribute out of the update (PUT) body
	// unless its value changed, and drops any parent object that leaves empty.
	// For backends that act on every field present in an update delta — AWS EFS
	// calls UpdateFileSystem whenever spec.updateRequest is present, and AWS
	// rejects an unchanged throughput, so an unrelated (description/backup)
	// update failed. Matches the AWS provider, which only calls UpdateFileSystem
	// when the throughput settings changed. An unchanged value is still sent when
	// a requiredIf rule requires it and one of that rule's condition attributes
	// changed (switching EFS back to provisioned carries the throughput).
	UpdateOnlyIfChanged bool `json:"updateOnlyIfChanged,omitempty"`

	// CaseInsensitive marks a string whose value compares case-insensitively —
	// an Azure ARM id, where "resourceGroups" and "resourcegroups" name the same
	// resource and the API is free to return either. A case-only difference
	// then never replaces the resource (a forceNew attribute plans an in-place,
	// state-only change), a read that returns other casing keeps the stored
	// value, and an update request carries the stored casing so a backend's
	// case-sensitive immutability check isn't tripped. Only valid on strings.
	CaseInsensitive bool `json:"caseInsensitive,omitempty"`

	// RecomputeWhenChanged, on an optional+computed string, names the top-level
	// inputs whose change invalidates the value the API derived for it. When one
	// of them changes and this attribute is unset in config, the plan marks it
	// unknown instead of keeping the prior value, so the update leaves it out of
	// the request and the backend derives it afresh. Without it, the prior value
	// (UseStateForUnknown) is re-sent as if the user had set it: switching an SQS
	// queue from SseKms to SseKmsRg kept the old "alias/aws/sqs" key instead of
	// taking the resource group's key.
	RecomputeWhenChanged []string `json:"recomputeWhenChanged,omitempty"`

	// Default supplies a static default for Optional+Computed attributes.
	// Interpreted according to Type.
	Default *json.RawMessage `json:"default,omitempty"`

	// OneOf constrains a string attribute to an enumerated set. On a
	// list(string), set(string) or map(string) it constrains every element (map:
	// every value) instead — as do Pattern, MinLength and MaxLength.
	OneOf []string `json:"oneOf,omitempty"`

	// Pattern constrains a string attribute to a Go regular expression, and
	// MaxLength caps its length. Both are validated at plan time, so a value the
	// API would reject fails before any call is made rather than surfacing as a
	// 400 mid-apply — e.g. an allocation tag, which the platform validates against
	// the Kubernetes label-value rule before stamping it into a nodeSelector.
	//
	// String attributes only; validate() rejects them on any other type, since a
	// silently-ignored constraint reads as validation that is not happening.
	// PatternDescription, when set, replaces the raw regex in the error message —
	// prefer it, as a regex is rarely actionable to the reader.
	// MinLength floors the length, for an API whose minimum a pattern cannot
	// express: Go's RE2 has no lookahead, so "at least 2 characters overall"
	// across optionally-repeating path segments — an AWS ECR repository name —
	// cannot be written as one regex without duplicating every alternative.
	Pattern            string `json:"pattern,omitempty"`
	PatternDescription string `json:"patternDescription,omitempty"`
	MaxLength          int    `json:"maxLength,omitempty"`
	MinLength          int    `json:"minLength,omitempty"`

	// MinItems, when > 0, requires a list/set attribute to have at least this
	// many elements (validated at plan time). Use for collections the API
	// rejects when empty, e.g. a permission set's allowed_workspaces.
	MinItems int `json:"minItems,omitempty"`

	// MaxItems, when > 0, caps a list/set attribute at this many elements
	// (validated at plan time), e.g. admin_user.roles, which holds exactly one
	// role. Rejected at spec load on any other type, when negative, or when
	// below MinItems.
	MaxItems int `json:"maxItems,omitempty"`

	// Min / Max bound a numeric attribute (int or number) inclusively, validated
	// at plan time. Use for ranges the API enforces, e.g. limit_usd >= 0.01.
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`

	// APIPath is the default dot-path in the API body this attribute maps to,
	// e.g. "spec.region". Array element extraction is supported for read-back
	// via "result.subnets[].subnetId". Used for both directions unless
	// overridden below.
	//
	// Defaulting differs by level on purpose: a TOP-LEVEL attribute with an
	// empty path is treated as non-API (not sent, not read back) — this is how
	// path-parameter attributes like workspace_id are excluded from the body. A
	// NESTED field with an empty path defaults to its own name. So a top-level
	// body field must declare its apiPath explicitly (even apiPath:"name"),
	// while an identical nested field does not.
	APIPath string `json:"apiPath,omitempty"`

	// RequestPath / ResponsePath override APIPath when the request and response
	// models place the same value at different paths — e.g. send to
	// "spec.region" but read back from "configuration.region". Each falls back
	// to APIPath when empty.
	RequestPath  string `json:"requestPath,omitempty"`
	ResponsePath string `json:"responsePath,omitempty"`

	// ResponsePaths is an ordered list of response dot-paths; on read the engine
	// stores the value at the FIRST path that yields a non-null, non-empty
	// result. Use for a cloud-agnostic value that lives at different paths per
	// cloud (e.g. an EKS cluster id at result.clusterArn but an AKS cluster id at
	// result.azure.clusterId) so a single attribute is populated regardless of
	// cloud, or to fall back to the requested value when a cloud does not report
	// the live one (cluster_baseline's version: result.version on EKS, spec.version
	// on AKS).
	//
	// It governs the READ direction only and takes precedence there over
	// apiPath/responsePath. It is never itself sent in a request, so a
	// computed-only attribute needs nothing else; an optional+computed attribute
	// that must also be SENT pairs it with an explicit RequestPath (or APIPath).
	ResponsePaths []string `json:"responsePaths,omitempty"`

	// DataSourceResponsePaths gives the generated data source (and its
	// ephemeral twin) its own ordered read paths for a top-level attribute,
	// taking precedence there over responsePaths/responsePath/apiPath. The
	// resource ignores it entirely. Use it to report a value the resource
	// deliberately does not read back: a create-only setting with no update,
	// where reading an out-of-band change would plan a diff that can never be
	// applied (native_host metadata_hop_limit), or a map the resource only
	// sends (k8s metadata labels). An attribute with no read path at all is
	// otherwise left out of the data source schema.
	DataSourceResponsePaths []string `json:"dataSourceResponsePaths,omitempty"`

	// CreatePath / UpdatePath override RequestPath (and APIPath) for the POST
	// and PUT bodies respectively. Use when the API uses different DTOs for
	// create vs update (e.g. spec.createRequest vs spec.updateRequest). Each
	// falls back to RequestPath, then APIPath, when empty.
	CreatePath string `json:"createPath,omitempty"`
	UpdatePath string `json:"updatePath,omitempty"`

	// UpdateBoolTrueValue, for a string attribute, makes the update (PUT) body
	// carry a BOOLEAN at UpdatePath instead of the string: true when the value
	// equals UpdateBoolTrueValue, else false. Use when create and update take
	// different shapes for the same setting — e.g. AWS ECR create takes
	// imageTagMutability="IMMUTABLE" (string) while update takes
	// enableTagImmutability=true (bool). Only applies to the update body (create
	// still writes the raw string via CreatePath). Requires UpdatePath.
	UpdateBoolTrueValue string `json:"updateBoolTrueValue,omitempty"`

	// SendFromState makes a COMPUTED-ONLY attribute be sent in request bodies,
	// carrying the value Terraform already holds in state. Without it, computed-only
	// attributes are never sent (see bodyFromRaw) because they are outputs — which is
	// right for most of them.
	//
	// Use it for a server-assigned field that the API nonetheless expects back on
	// update, which happens when the backend rebuilds its stored document from the
	// request body: anything the body omits is dropped. Azure Managed Redis is such an
	// API — a computed-only scope_ids was silently wiped from the stored record by any
	// update, losing the resource's link to its cloud provider account.
	//
	// The alternative is marking such a field Optional purely so the body builder will
	// send it, which misrepresents a server-assigned value as user-settable and invites
	// someone to set it. SendFromState keeps the attribute honestly read-only.
	//
	// Implies UseStateForUnknown (see useStateForUnknown): the value has to be known at
	// plan time to be sendable. On create there is no prior state, so the value is
	// unknown and is correctly omitted — which is what the API wants, since the server
	// has not assigned it yet.
	SendFromState bool `json:"sendFromState,omitempty"`

	// CreateOnly marks an attribute that is only sent in the POST (create)
	// body and never in the PUT (update) body. Useful for fields that are
	// immutable after creation but not forceNew (e.g. code source for Lambda).
	CreateOnly bool `json:"createOnly,omitempty"`

	// NoSend marks an attribute that maps from the response but is never sent in
	// the request (computed-only fields like status, vpc_id).
	NoSend bool `json:"noSend,omitempty"`

	// WriteOnly makes a top-level string attribute a Terraform write-only
	// argument (Terraform 1.11+): the value is read from config, sent in the
	// request, and never stored in plan or state. It is declared next to the
	// existing state-stored attribute it is an alternative to (same request
	// path), which stays unchanged for older Terraform versions.
	//
	// A write-only value cannot be diffed, so the paired VersionAttribute
	// decides when it is sent: always on create, and on update only when the
	// version changes. Request paths only (createPath / updatePath /
	// requestPath): with no response path, no read fills it and the data
	// source never exposes it.
	WriteOnly bool `json:"writeOnly,omitempty"`

	// VersionAttribute names the optional int attribute that triggers sending a
	// WriteOnly value on update. Required with WriteOnly; the named attribute
	// has no paths of its own (it lives only in config and state). While it is
	// set, an attribute sharing the write-only one's create path that is null
	// in state stays null on refresh, so the alternative never reads the secret
	// back into state.
	VersionAttribute string `json:"versionAttribute,omitempty"`

	// SendOnEveryUpdate, with WriteOnly, sends the value on every update, not
	// only when the version changes — for a backend whose update cannot work
	// without it (Key Vault secrets: a value-less update takes a metadata path
	// that fails). Matches what the state-stored alternative already does,
	// since that one is always in the plan and so in every update body.
	SendOnEveryUpdate bool `json:"sendOnEveryUpdate,omitempty"`

	// ResendWhenOmitted, with WriteOnly on a MergeUpdateIntoCurrent resource,
	// sends the config value in an update that is not rotating it whenever the
	// current record has no value (absent, empty or masked) at its update path.
	// For a backend that persists the secret but never returns it (RDS / RDS
	// cluster / ElastiCache since backend #721): the merged record would
	// otherwise drop the secret, the backend would see the spec as changed and
	// flip a skill-provisioned resource to Processing before restoring the stored
	// value, and no reconcile would ever bring it back to Complete. While the
	// record still returns the secret, the stored value is kept as before. Only
	// for a persisted field; never for a spec.updateRequest-style action, where
	// sending the value performs a change (a new secret version).
	ResendWhenOmitted bool `json:"resendWhenOmitted,omitempty"`

	// WriteOnlyInto, with WriteOnly on a map(string) attribute, names the
	// top-level Terraform attribute (a DuploAI credential list or object) whose
	// credential_fields[].value leaves receive the map's entries in the request
	// body, instead of a request path. The engine knows the one credential shape:
	// a list(object) target matched by its string child `name` (map key
	// "<name>/<field key>", split at the last '/') or an object target (map key
	// is the field key), with a list(object) child `credential_fields` matched by
	// string child `key`; the value goes to string child `value` and bool child
	// `is_sensitive` is set true. Body keys come from those attributes' own
	// apiPaths. Used where the secret's state-stored alternative is a leaf inside
	// an optional+computed nested attribute, which Terraform cannot mark
	// write-only (admin_provider credential values). The paired VersionAttribute
	// still decides when the entries are re-sent.
	WriteOnlyInto string `json:"writeOnlyInto,omitempty"`

	// FilterResponseKeys, for a map(string) attribute (including one nested inside
	// an object, e.g. azure.tags), drops matching keys from the response map before
	// it is stored in state. Each pattern is an exact key, or a prefix when it ends
	// in "*" (e.g. "duplocloud-ai-*"). Use when the backend injects its own entries
	// into a map the user only partially manages (e.g. the ALB controller adds
	// alb.ingress.kubernetes.io/{security-groups,subnets,...} annotations, or the
	// platform stamps managed duplocloud-ai-* tags), which would otherwise show
	// perpetual drift as Terraform tries to remove the server-added keys. Keys the
	// user sets are preserved, so there is no "cannot remove a key" limitation:
	// keys that do not match a pattern are never dropped, and a matching key the
	// user explicitly declares (present in the plan on create/update, in prior
	// state on read) round-trips too — otherwise declaring a server-stamped key
	// would leave it out of state and re-open the diff on every plan. A lone "*"
	// therefore means "state holds only the keys I declare".
	//
	// Rejected at spec load (validateAttributes) on anything but a map(string), on
	// an attribute that carries nested attributes, and on an empty pattern. Not
	// applied on the data source path, which reports the API response verbatim.
	FilterResponseKeys []string `json:"filterResponseKeys,omitempty"`

	// ReservedKeyPrefixes, for a top-level map(string) attribute, makes validate
	// WARN (never fail, so existing configs keep planning) about each configured
	// key starting with one of the prefixes: keys the backend strips from the
	// object it stores (the platform-reserved duplocloud.ai/ Kubernetes labels
	// and annotations), so they can never round-trip.
	ReservedKeyPrefixes []string `json:"reservedKeyPrefixes,omitempty"`

	// MapValuePath, for a map(string) attribute, unwraps a response whose entries
	// are objects rather than plain strings: each value is replaced by the named
	// field. Use when the backend stores per-entry bookkeeping alongside the value
	// but accepts the flat {"key":"value"} shape on write, so Terraform can expose
	// an ordinary map(string) in both directions — resource_group.tags is the case
	// this exists for, where the API returns {"cost-center":{"value":"fin-1024",
	// "remove":false}}. Entries whose named field is missing or not a string are
	// dropped. Read-side only: requests still send the flat map.
	MapValuePath string `json:"mapValuePath,omitempty"`

	// MapDropWhenTrue names a sibling boolean field, inside the same wrapped entry
	// MapValuePath unwraps, that marks an entry as not-really-there. Entries whose
	// flag is true are dropped from state entirely. Use for a backend that soft-
	// deletes map entries — resource_group.tags keeps a removed tag in the map with
	// "remove":true until a reconciler has taken it off every resource, and without
	// this the key would reappear in state on the next read and diff forever
	// against a config that no longer lists it. Requires MapValuePath.
	MapDropWhenTrue string `json:"mapDropWhenTrue,omitempty"`

	// NormalizeCsvOrder, for a string attribute, sorts the comma-separated tokens
	// of the response value into a canonical (lexical) order before storing it in
	// state. Use for backend fields whose elements are order-insensitive but
	// returned in a non-deterministic order (e.g. AWS MSK bootstrap broker
	// strings), which would otherwise show perpetual drift on refresh.
	NormalizeCsvOrder bool `json:"normalizeCsvOrder,omitempty"`

	// NormalizeVersion, for a string attribute, truncates the response value to
	// its major.minor components (first two dot-separated parts) before storing
	// it in state. Use for a Kubernetes/semver version the user specifies at
	// minor precision (e.g. "1.35") but the backend resolves to a patch version
	// (e.g. AKS returns "1.35.6"), which would otherwise show perpetual drift —
	// and on a forceNew field, forced replacement. Values with two or fewer
	// components (e.g. EKS "1.34") are returned unchanged.
	NormalizeVersion bool `json:"normalizeVersion,omitempty"`

	// NormalizeTimestamp, for a computed-only string attribute, rewrites an
	// RFC 3339 response value to a single canonical spelling before storing it in
	// state: UTC, a "Z" offset, whole seconds. Use for a server-assigned
	// timestamp, because the write and read responses do not agree on how they
	// render one and the difference reads as drift on every plan:
	//
	//   POST/PUT response  2026-06-30T04:37:53.1452297Z  (.NET ticks, from memory)
	//   GET response       2026-06-30T04:37:53.145Z      (milliseconds, from storage)
	//
	// Same instant, different string, so refresh reports "Objects have changed
	// outside of Terraform" after every apply. The fraction is dropped rather
	// than kept at a fixed width because any digit that survives is a digit the
	// two sides could still disagree about; these fields are only ever read at
	// second resolution. Canonicalizing both sides also absorbs the platform's
	// two offset spellings (a .NET DateTimeOffset with a zero offset serializes
	// as "+00:00", a UTC DateTime as "Z"), which drifts the same way.
	//
	// Values that do not parse as RFC 3339, and the empty string, pass through
	// untouched.
	//
	// Rejected at spec load on a non-string type, or on an attribute the user can
	// set (required, or optional): rewriting a configured value makes the stored
	// value disagree with the plan, which Terraform rejects as an inconsistent
	// result after apply. A user-settable timestamp needs preserve-the-prior-value
	// semantics instead, which this flag deliberately does not provide.
	NormalizeTimestamp bool `json:"normalizeTimestamp,omitempty"`

	// StringBool, for a bool attribute, carries the value over the wire as the
	// STRING "true"/"false" instead of a JSON boolean, and parses the string back
	// to a bool on read. Use when the field lives in a string-valued container the
	// API cannot hold a real boolean in — chiefly a Dictionary<string,string>
	// metadata map, where a JSON bool fails to deserialize.
	//
	// On read, "true" matches case-insensitively; every other non-null value is
	// false. That mirrors the platform's own convention for these keys, where only
	// an explicit "true" enables the behaviour (see delete_protection). A key that
	// is absent from the response stays null rather than becoming false, so a value
	// the user set but the server dropped still surfaces as drift.
	StringBool bool `json:"stringBool,omitempty"`

	// PreserveOnEmptyResponse keeps the value already held for this attribute —
	// the configured plan value on create/update, the prior state value on
	// refresh — whenever the API response comes back null, empty, or masked
	// ("********…", the backend's SecretHelper.MaskValue form) for it. Use for
	// write-only fields the backend accepts but never echoes: e.g. an
	// admin_provider credential secret, which the API redacts to "" on every
	// read, or a Postgres administrator password, which it returns masked.
	// Without it the redacted value lands in state, which fails the apply with
	// "provider produced inconsistent result after apply" and shows perpetual
	// drift afterwards. Any other response value always wins, so an out-of-band
	// rotation the API does surface is still picked up.
	//
	// Valid on a leaf (string/bool/number) attribute at the top level or nested
	// inside an object, list(object) or map(object): inside a collection the
	// prior value is paired positionally (list by index, map by key). Inside
	// set(object) element order is not stable, so nothing is preserved there.
	PreserveOnEmptyResponse bool `json:"preserveOnEmptyResponse,omitempty"`

	// EquivalentResponseValues, for a user-settable top-level string attribute,
	// maps a configured value to the response values the API reports in its
	// place. When the value already held (the plan on create/update, the prior
	// state on refresh) is a key and the response carries one of its values, the
	// held value is kept. Use for a setting the cloud resolves into a concrete
	// value and reports only in resolved form: e.g. SSM tier "Intelligent-Tiering",
	// which AWS stores and reports as "Standard" or "Advanced". Without it every
	// plan shows the resolved value changing back to the configured one, and every
	// apply rewrites the resource. Any response value not listed always wins, so a
	// real change is still picked up; on import there is no held value, so the
	// resolved one lands in state and the first apply adopts the configured value.
	EquivalentResponseValues map[string][]string `json:"equivalentResponseValues,omitempty"`

	// OrderByKey, for a list(object) attribute, names a nested string attribute
	// whose value is used to sort the list into a canonical (lexical) order. The
	// engine sorts both the planned config (via a plan modifier) and the API
	// response (before storing state), so a backend that returns the elements in a
	// different order than the user declared them does not show order-only drift.
	// Use for order-insensitive collections that have a natural unique key (e.g.
	// Azure network subnets/NAT gateways/NSG rules keyed by name). The named
	// nested attribute must exist and be of type string.
	OrderByKey string `json:"orderByKey,omitempty"`

	// MatchByKey, for a list(object) attribute, names a nested string attribute
	// used to pair response elements with the plan (apply) or prior state
	// (refresh) instead of by index. Response elements are put in the base's key
	// order and elements whose key is not in the base are dropped, so a backend
	// that appends server-generated elements (admin_provider credential_fields:
	// a generated AWS externalId) causes neither an inconsistent result nor a
	// perpetual diff. With no base (import, unset) the full response is kept.
	// The named nested attribute must exist, be a string, and be required.
	// Mutually exclusive with orderByKey.
	MatchByKey string `json:"matchByKey,omitempty"`

	// UpdateIntent, when set (and the resource has SingleIntentUpdate), makes this
	// attribute mutable via a single-intent update: a change issues a dedicated
	// PUT carrying the discriminator + this attribute's new value. Requires the
	// resource-level SingleIntentUpdate config.
	UpdateIntent *UpdateIntentSpec `json:"updateIntent,omitempty"`

	// Attributes holds the nested fields when Type is an object form
	// ("object", "list(object)", "set(object)", "map(object)"). Each nested
	// field is itself an AttributeSpec, so objects nest to any depth. A nested
	// field's apiPath/requestPath/responsePath is relative to its parent
	// object; an empty path defaults to the field name.
	Attributes []AttributeSpec `json:"attributes,omitempty"`

	// PreserveUnmanagedInto pairs this writable collection attribute with a
	// computed sibling attribute (named here) so that entries the server adds
	// out-of-band survive Terraform's full-document updates. On READ, ids the
	// API returns that are NOT in this attribute's managed set are routed into
	// the sibling; on WRITE, the request sends the UNION of this attribute and
	// the sibling, so server-owned entries (e.g. a Kubernetes scope the backend
	// attaches when a cluster is created) are not cleared. Only valid on a
	// top-level set(string)/list(string). The named sibling must be a
	// computed + noSend attribute of the same type with no apiPath.
	PreserveUnmanagedInto string `json:"preserveUnmanagedInto,omitempty"`

	// preserveTarget is set internally (not from JSON) when another attribute
	// names this one via PreserveUnmanagedInto. It makes the computed sibling
	// adopt UseStateForUnknown so its prior-state value is known at plan time —
	// required for the union-on-write to keep server-managed entries.
	preserveTarget bool

	// nested is set internally (not from JSON) on an attribute declared inside
	// an object-typed attribute. See preserveNonNullOnly.
	nested bool

	// underForceNew is set internally on a nested attribute when any ancestor
	// is forceNew. See preserveNonNullOnly.
	underForceNew bool
}

// requestPath / responsePath resolve the effective per-direction path.
func (a AttributeSpec) requestPath() string {
	if a.RequestPath != "" {
		return a.RequestPath
	}
	return a.APIPath
}

func (a AttributeSpec) responsePath() string {
	if a.ResponsePath != "" {
		return a.ResponsePath
	}
	return a.APIPath
}

// responsePathList returns the ordered read-direction paths for an attribute:
// the explicit ResponsePaths fallback list when set, otherwise the single
// resolved responsePath (empty slice when neither is present).
func (a AttributeSpec) responsePathList() []string {
	if len(a.ResponsePaths) > 0 {
		return a.ResponsePaths
	}
	if p := a.responsePath(); p != "" {
		return []string{p}
	}
	return nil
}

// effectiveCreatePath resolves the path used in POST (create) bodies.
// Priority: createPath > requestPath > apiPath.
func (a AttributeSpec) effectiveCreatePath() string {
	if a.CreatePath != "" {
		return a.CreatePath
	}
	return a.requestPath()
}

// effectiveUpdatePath resolves the path used in PUT (update) bodies.
// Returns "" for createOnly fields so they are skipped on update.
// Priority: updatePath > requestPath > apiPath.
func (a AttributeSpec) effectiveUpdatePath() string {
	if a.CreateOnly {
		return ""
	}
	if a.UpdatePath != "" {
		return a.UpdatePath
	}
	return a.requestPath()
}

// ConstantField injects a fixed value into every request body at the given
// dot-path. Use for envelope/discriminator fields the API requires but that are
// not user-configurable schema attributes, e.g. {"path": "kind", "value": "Network"}.
type ConstantField struct {
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// RequiredIfRule requires Attribute to be set when its condition holds. Two
// forms:
//   - Single (back-compat): Attribute is required when WhenAttribute == WhenEquals.
//   - Compound: Attribute is required when ALL of When match (logical AND); each
//     condition is equals or notEquals. Use this for rules like "required when
//     engine != Memcached AND cluster_mode == Enabled".
//
// A condition reads the config value, falling back to the attribute's spec
// default when the user omitted it — so a condition on a defaulted field (e.g.
// cluster_mode defaulting to "Disabled") still evaluates correctly.
type RequiredIfRule struct {
	Attribute     string                `json:"attribute"`
	WhenAttribute string                `json:"whenAttribute,omitempty"`
	WhenEquals    string                `json:"whenEquals,omitempty"`
	When          []RequiredIfCondition `json:"when,omitempty"`
}

// RequiredIfCondition is one term of a compound requiredIf rule. Exactly one of
// Equals / NotEquals / IsEmpty is set. IsEmpty matches when the (config-or-
// default) value is empty — used for "required unless X is set" rules, e.g.
// engine_version required when snapshot_name is empty.
type RequiredIfCondition struct {
	// Attribute names the attribute to test. A dot-path addresses a leaf inside an
	// object attribute, e.g. "upgrade_settings.max_surge_type". Only InvalidWhen
	// rules support dot-paths; RequiredIf conditions are top-level only.
	Attribute string `json:"attribute"`
	Equals    string `json:"equals,omitempty"`
	NotEquals string `json:"notEquals,omitempty"`
	IsEmpty   bool   `json:"isEmpty,omitempty"`

	// IsNotEmpty is the inverse of IsEmpty: the condition holds when the attribute
	// IS set. Note that isEmpty:false does NOT mean this — an unset bool reads as
	// "no operator", so the presence test needs its own key. Use it to express
	// all-or-nothing pairs, which are otherwise inexpressible: two requiredIf rules
	// pointing at each other make either field mandatory once the other is set.
	//
	// For a collection the answer is by element count, so an explicit empty list
	// counts as not set — matching an API that tests the list's length.
	IsNotEmpty bool `json:"isNotEmpty,omitempty"`

	// Numeric comparisons, for int and number attributes. A null config value
	// falls back to the attribute's default, so a rule still catches a bad
	// combination of one explicit value and one defaulted one. When no default
	// exists either, the condition does not hold — there is nothing to compare.
	GreaterThan *float64 `json:"greaterThan,omitempty"`
	LessThan    *float64 `json:"lessThan,omitempty"`

	// LessThanAttribute holds when this attribute's value is below the named
	// attribute's value. Both must be numeric; a dot-path is allowed.
	LessThanAttribute string `json:"lessThanAttribute,omitempty"`

	// Matches / NotMatches test a string attribute against a Go (RE2) regular
	// expression, unanchored (the pattern carries its own ^ / $) and case-sensitive.
	// InvalidWhen only. Deprovision skipWhen rejects them at load; requiredIf counts
	// only equals/notEquals/isEmpty/isNotEmpty, so a lone matches fails its
	// exactly-one check but one set beside equals is ignored.
	// A null, empty or unknown value satisfies NEITHER operator, so
	// a missing value never trips a rule (the attribute's own required/pattern check
	// owns that), and the attribute default is not applied.
	Matches    string `json:"matches,omitempty"`
	NotMatches string `json:"notMatches,omitempty"`
}

// InvalidWhenRule rejects a configuration at plan time when every one of its
// conditions holds. See ResourceSpec.InvalidWhen.
type InvalidWhenRule struct {
	// When lists the conditions, AND-ed together.
	When []RequiredIfCondition `json:"when"`

	// Message is shown to the user. Required: it is the only thing that explains
	// which combination is wrong and what to do about it, so it should name the
	// attributes and the rule, not just report failure.
	Message string `json:"message"`

	// Attribute optionally names the attribute the error is reported against, so
	// the diagnostic points at the field the user should change. Defaults to the
	// first condition's attribute. A dot-path is allowed.
	Attribute string `json:"attribute,omitempty"`
}

// conditions normalizes a rule to its list of AND-ed conditions (the single
// WhenAttribute/WhenEquals form becomes one condition).
func (r RequiredIfRule) conditions() []RequiredIfCondition {
	if len(r.When) > 0 {
		return r.When
	}
	return []RequiredIfCondition{{Attribute: r.WhenAttribute, Equals: r.WhenEquals}}
}

// WaiterSpec drives the generic poller.
type WaiterSpec struct {
	// StatusPath is the dot-path to the status string in the read response.
	StatusPath string `json:"statusPath"`
	// SuccessState is the terminal success value.
	SuccessState string `json:"successState"`
	// ReadyPath / ReadyState add an optional secondary success gate: the resource
	// is only considered provisioned once the status reaches SuccessState AND the
	// value at ReadyPath equals ReadyState. Use for resources whose status flips
	// to "complete" before a downstream signal is ready (e.g. an EC2 host whose
	// status is Complete but live_state is not yet "running"). Both must be set
	// to enable the gate; failure detection still uses StatusPath/FailureStates.
	ReadyPath  string `json:"readyPath,omitempty"`
	ReadyState string `json:"readyState,omitempty"`
	// ReadyFailurePath / ReadyFailureStates add an optional failure gate keyed
	// off a second read-response signal, independent of StatusPath/FailureStates
	// — e.g. the reason on a Kubernetes-style Ready condition
	// (conditions[type=Ready].reason). When the value at ReadyFailurePath is a
	// key in ReadyFailureStates, the wait aborts immediately instead of polling
	// until timeout. Use for resources whose wrapper status reaches
	// SuccessState (e.g. a k8s object was applied) well before a downstream
	// controller (e.g. Flux) reports whether it actually succeeded. Both fields
	// must be set together.
	ReadyFailurePath   string            `json:"readyFailurePath,omitempty"`
	ReadyFailureStates map[string]string `json:"readyFailureStates,omitempty"`
	// PopulatedPath / PopulatedPathAttribute add an optional, user-gated wait: the
	// engine adds a boolean control attribute named PopulatedPathAttribute (e.g.
	// "wait_for_load_balancer") to the resource. When the user sets it true, Create
	// and Update keep polling — after the normal status/ready gate is met — until
	// the value at PopulatedPath (a read-response dot-path, e.g.
	// "result.k8sResource.status.loadBalancer.ingress") becomes non-empty, or the
	// operation timeout elapses. Used for async cloud side effects the API fills in
	// after the resource itself is Complete (e.g. a load balancer address assigned
	// by the cloud controller). Ignored when the control attribute is false/unset.
	// Both fields must be set together.
	PopulatedPath          string `json:"populatedPath,omitempty"`
	PopulatedPathAttribute string `json:"populatedPathAttribute,omitempty"`
	// FailureStates maps terminal failure values to human-readable reasons.
	FailureStates map[string]string `json:"failureStates"`
	// FailureRetries is how many extra polls to tolerate after first seeing a
	// failure state before treating it as terminal. Use it for backends that
	// report a transient failure mid-provisioning (a first attempt fails, the
	// worker retries) and then recover. Defaults to 0 (abort on first failure).
	FailureRetries int `json:"failureRetries,omitempty"`

	// FetchRetries is how many consecutive failed polls to tolerate before
	// giving up. A read that never lands says nothing about the resource, so
	// aborting on the first one fails creates that are actually succeeding.
	// Defaults to defaultFetchRetries when unset.
	FetchRetries int `json:"fetchRetries,omitempty"`
	// DeprovisionedState is the terminal status reached after a deprovision step
	// completes (e.g. "DeProvisioned"). Required only for resources whose
	// endpoint declares a Deprovision operation; the delete flow waits for this
	// state before issuing the final delete call.
	DeprovisionedState string `json:"deprovisionedState,omitempty"`
	// FailureDetailPath optionally points to a field with extra error context.
	FailureDetailPath string `json:"failureDetailPath,omitempty"`
	// PollIntervalSeconds defaults to 10 when zero.
	PollIntervalSeconds int `json:"pollIntervalSeconds,omitempty"`
	// FailurePollIntervalSeconds overrides PollIntervalSeconds when the resource
	// is in a failure state during a retry. Use a longer value to give the
	// backend more time to self-recover between polls. Falls back to
	// PollIntervalSeconds when zero.
	FailurePollIntervalSeconds int `json:"failurePollIntervalSeconds,omitempty"`
	// CreateTimeoutMinutes / UpdateTimeoutMinutes / DeleteTimeoutMinutes
	// supply default operation timeouts (overridable via the timeouts block).
	CreateTimeoutMinutes int `json:"createTimeoutMinutes,omitempty"`
	UpdateTimeoutMinutes int `json:"updateTimeoutMinutes,omitempty"`
	DeleteTimeoutMinutes int `json:"deleteTimeoutMinutes,omitempty"`
}

// defaultWaiterSpec returns the waiter defaults shared by all DuploAI resources.
// A spec's "waiter" block needs only the fields that differ from these values.
func defaultWaiterSpec() WaiterSpec {
	return WaiterSpec{
		StatusPath:   "status",
		SuccessState: "Complete",
		FailureStates: map[string]string{
			"Failed":             "provisioning failed",
			"Blocked":            "provisioning is blocked",
			"WaitingForApproval": "provisioning is waiting for manual approval, which Terraform cannot provide",
			"DeprovisionFailed":  "deprovisioning failed",
		},
		FailureDetailPath:    "blockedReason",
		PollIntervalSeconds:  10,
		FetchRetries:         5,
		CreateTimeoutMinutes: 30,
		UpdateTimeoutMinutes: 30,
		DeleteTimeoutMinutes: 15,
	}
}

// applyWaiterDefaults fills zero-value WaiterSpec fields from the shared defaults.
// Per-spec fields (deprovisionedState, failureRetries) are left unchanged.
func applyWaiterDefaults(w *WaiterSpec) {
	d := defaultWaiterSpec()
	if w.StatusPath == "" {
		w.StatusPath = d.StatusPath
	}
	if w.SuccessState == "" {
		w.SuccessState = d.SuccessState
	}
	if len(w.FailureStates) == 0 {
		w.FailureStates = d.FailureStates
	}
	if w.FailureDetailPath == "" {
		w.FailureDetailPath = d.FailureDetailPath
	}
	if w.PollIntervalSeconds == 0 {
		w.PollIntervalSeconds = d.PollIntervalSeconds
	}
	if w.CreateTimeoutMinutes == 0 {
		w.CreateTimeoutMinutes = d.CreateTimeoutMinutes
	}
	if w.UpdateTimeoutMinutes == 0 {
		w.UpdateTimeoutMinutes = d.UpdateTimeoutMinutes
	}
	if w.DeleteTimeoutMinutes == 0 {
		w.DeleteTimeoutMinutes = d.DeleteTimeoutMinutes
	}
}

// loadResourceSpecs reads and validates every embedded JSON spec, sorted by
// name for deterministic resource registration order.
//
// The embedded specs are immutable, so the result is computed once per process
// and shared; callers must treat the returned specs as read-only. Every
// Terraform command re-enters provider startup, so re-parsing ~100 specs each
// time dominated test runtime under -race.
func loadResourceSpecs() ([]ResourceSpec, error) {
	specsOnce.Do(func() { cachedSpecs, cachedSpecsErr = loadResourceSpecsUncached() })
	if cachedSpecsErr != nil {
		return nil, cachedSpecsErr
	}
	return slices.Clone(cachedSpecs), nil
}

var (
	specsOnce      sync.Once
	cachedSpecs    []ResourceSpec
	cachedSpecsErr error
)

func loadResourceSpecsUncached() ([]ResourceSpec, error) {
	entries, err := fs.ReadDir(specFS, "specs")
	if err != nil {
		return nil, fmt.Errorf("reading embedded specs: %w", err)
	}
	specs := make([]ResourceSpec, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, readErr := specFS.ReadFile("specs/" + e.Name())
		if readErr != nil {
			return nil, fmt.Errorf("reading spec %s: %w", e.Name(), readErr)
		}
		if dupErr := checkDuplicateKeys(data); dupErr != nil {
			return nil, fmt.Errorf("parsing spec %s: %w", e.Name(), dupErr)
		}
		var spec ResourceSpec
		if jsonErr := json.Unmarshal(data, &spec); jsonErr != nil {
			return nil, fmt.Errorf("parsing spec %s: %w", e.Name(), jsonErr)
		}
		if validErr := spec.validate(); validErr != nil {
			return nil, fmt.Errorf("invalid spec %s: %w", e.Name(), validErr)
		}
		markPreserveTargets(spec.Attributes)
		if spec.Waiter != nil {
			applyWaiterDefaults(spec.Waiter)
		}
		specs = append(specs, spec)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs, nil
}

// validate checks a spec for internal consistency before it is used to build a
// resource. Failing fast at startup beats a confusing runtime panic.
// lookupName is the data source's lookup attribute name — LookupAttribute when
// set, otherwise the engine default "id".
func (s *ResourceSpec) lookupName() string {
	if s.LookupAttribute != "" {
		return s.LookupAttribute
	}
	return "id"
}

// lookupDescription is the lookup attribute's description, defaulting to the
// generic text used before LookupAttribute existed.
func (s *ResourceSpec) lookupDescription() string {
	if s.LookupDescription != "" {
		return s.LookupDescription
	}
	return "ID of the object to look up."
}

func (s *ResourceSpec) validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	// idPath names where the object id lives in a create response, so it is
	// required only for specs that create objects. An association resource has no
	// object of its own — its identity is the path parameters — and a
	// dataSourceOnly spec never creates anything: its id is supplied by the user
	// and read straight from config. Requiring idPath there would force a value
	// that nothing reads.
	if s.IDPath == "" && s.Association == nil && !s.DataSourceOnly {
		return fmt.Errorf("idPath is required")
	}
	if s.Endpoint.UriBase == "" {
		return fmt.Errorf("endpoint.uriBase is required")
	}
	seen, err := validateAttributes(s.Attributes)
	if err != nil {
		return err
	}
	for _, a := range s.Attributes {
		if len(a.RecomputeWhenChanged) == 0 {
			continue
		}
		if a.Type != "string" || !a.Optional || !a.Computed {
			return fmt.Errorf("attribute %q: recomputeWhenChanged is only valid on an optional+computed string", a.Name)
		}
		for _, in := range a.RecomputeWhenChanged {
			if !seen[in] || in == a.Name {
				return fmt.Errorf("attribute %q: recomputeWhenChanged references unknown attribute %q", a.Name, in)
			}
		}
	}
	if err := s.validateAssociation(seen); err != nil {
		return err
	}
	if seen["id"] {
		// id is reserved and injected by the engine.
		return fmt.Errorf("attribute %q is reserved", "id")
	}
	if s.LookupAttribute != "" {
		// Renaming the lookup key only affects the generated data source; a spec
		// with neither flag would silently ignore it.
		if !s.DataSource && !s.DataSourceOnly {
			return fmt.Errorf("lookupAttribute requires dataSource or dataSourceOnly")
		}
		// The engine injects the lookup attribute, so a spec attribute of the same
		// name would be overwritten without warning.
		if seen[s.LookupAttribute] {
			return fmt.Errorf("lookupAttribute %q collides with a declared attribute", s.LookupAttribute)
		}
	}
	if s.LookupDescription != "" && s.LookupAttribute == "" {
		return fmt.Errorf("lookupDescription requires lookupAttribute")
	}
	if err := s.validateStateUpgrades(seen); err != nil {
		return err
	}
	if err := s.validateWriteOnly(); err != nil {
		return err
	}
	if err := s.validateDataSourceResponsePaths(); err != nil {
		return err
	}
	// A misspelled input name would silently disable the rule rather than fail.
	for _, a := range s.Attributes {
		for _, in := range a.StableUnlessChanged {
			if !seen[in] {
				return fmt.Errorf("attribute %q: stableUnlessChanged references unknown attribute %q", a.Name, in)
			}
		}
	}
	if s.Ephemeral && !s.DataSource && !s.DataSourceOnly {
		return fmt.Errorf("ephemeral requires dataSource or dataSourceOnly")
	}
	if err := s.validateAlternateReadEndpoints(); err != nil {
		return err
	}
	for _, r := range s.RequiredIf {
		if !seen[r.Attribute] {
			return fmt.Errorf("requiredIf references unknown attribute %q", r.Attribute)
		}
		conds := r.conditions()
		if len(conds) == 0 {
			return fmt.Errorf("requiredIf rule for %q has no condition", r.Attribute)
		}
		for _, c := range conds {
			if !seen[c.Attribute] {
				return fmt.Errorf("requiredIf references unknown attribute %q", c.Attribute)
			}
			ops := 0
			if c.Equals != "" {
				ops++
			}
			if c.NotEquals != "" {
				ops++
			}
			if c.IsEmpty {
				ops++
			}
			if c.IsNotEmpty {
				ops++
			}
			if ops != 1 {
				return fmt.Errorf("requiredIf condition on %q must set exactly one of equals/notEquals/isEmpty/isNotEmpty", c.Attribute)
			}
		}
	}
	if err := s.validateSkipWhen(seen); err != nil {
		return err
	}
	for _, group := range s.ConflictsWith {
		if len(group) < 2 {
			return fmt.Errorf("conflictsWith group must list at least two attributes")
		}
		for _, name := range group {
			if !seen[name] {
				return fmt.Errorf("conflictsWith references unknown attribute %q", name)
			}
		}
	}
	if err := s.validateInvalidWhen(); err != nil {
		return err
	}
	if err := validatePreservePairs(s.Attributes); err != nil {
		return err
	}
	if err := validateSingleIntentUpdate(s); err != nil {
		return err
	}
	if s.Waiter != nil {
		rfp, rfs := s.Waiter.ReadyFailurePath, len(s.Waiter.ReadyFailureStates) > 0
		if (rfp != "") != rfs {
			return fmt.Errorf("waiter.readyFailurePath and waiter.readyFailureStates must be set together")
		}
		pp, pa := s.Waiter.PopulatedPath, s.Waiter.PopulatedPathAttribute
		if (pp == "") != (pa == "") {
			return fmt.Errorf("waiter.populatedPath and waiter.populatedPathAttribute must be set together")
		}
		if pa != "" {
			if pa == "id" || pa == "failure_retries" || pa == "timeouts" {
				return fmt.Errorf("waiter.populatedPathAttribute %q collides with a reserved attribute", pa)
			}
			if seen[pa] {
				return fmt.Errorf("waiter.populatedPathAttribute %q collides with a declared attribute", pa)
			}
		}
	}
	return nil
}

// validateSingleIntentUpdate checks the single-intent update configuration: any
// attribute with an UpdateIntent requires the resource-level SingleIntentUpdate
// block (with all three paths set) and a complete UpdateIntent.
func validateSingleIntentUpdate(s *ResourceSpec) error {
	var intents int
	for _, a := range s.Attributes {
		if a.UpdateIntent == nil {
			continue
		}
		intents++
		if a.UpdateIntent.DiscriminatorValue == "" || a.UpdateIntent.ValuePath == "" {
			return fmt.Errorf("attribute %q: updateIntent requires discriminatorValue and valuePath", a.Name)
		}
	}
	if s.SingleIntentUpdate != nil {
		si := s.SingleIntentUpdate
		if si.DiscriminatorPath == "" || si.ReadyPath == "" || si.ReadyState == "" {
			return fmt.Errorf("singleIntentUpdate requires discriminatorPath, readyPath, and readyState")
		}
	} else if intents > 0 {
		return fmt.Errorf("updateIntent on an attribute requires a resource-level singleIntentUpdate block")
	}
	return nil
}

// validateSkipWhen rejects deprovision skipWhen conditions deprovisionSkipped
// would misread. skipWhen shares RequiredIfCondition with invalidWhen, so
// matches / notMatches / greaterThan / lessThan / lessThanAttribute decode cleanly,
// but deprovisionSkipped evaluates only one of equals / notEquals / isEmpty /
// isNotEmpty on a top-level attribute: anything else is read as `equals ""` (no
// operator), drops an operator (two set), or never fires (unknown attribute), so
// the deprovision step is skipped or kept on the wrong test. A write-only
// attribute always reads null, and equals/notEquals on a collection compares a
// %v rendering, so both are rejected too.
func (s *ResourceSpec) validateSkipWhen(seen map[string]bool) error {
	dp := s.Endpoint.Deprovision
	if dp == nil {
		return nil
	}
	for _, c := range dp.SkipWhen {
		var bad []string
		if c.Matches != "" {
			bad = append(bad, "matches")
		}
		if c.NotMatches != "" {
			bad = append(bad, "notMatches")
		}
		if c.GreaterThan != nil {
			bad = append(bad, "greaterThan")
		}
		if c.LessThan != nil {
			bad = append(bad, "lessThan")
		}
		if c.LessThanAttribute != "" {
			bad = append(bad, "lessThanAttribute")
		}
		if len(bad) > 0 {
			return fmt.Errorf("deprovision skipWhen condition on %q uses %s; skipWhen supports only equals/notEquals/isEmpty/isNotEmpty",
				c.Attribute, strings.Join(bad, "/"))
		}
		if !seen[c.Attribute] {
			return fmt.Errorf("deprovision skipWhen references unknown attribute %q (top-level attributes only)", c.Attribute)
		}
		ops := 0
		for _, set := range []bool{c.Equals != "", c.NotEquals != "", c.IsEmpty, c.IsNotEmpty} {
			if set {
				ops++
			}
		}
		if ops != 1 {
			return fmt.Errorf("deprovision skipWhen condition on %q must set exactly one of equals/notEquals/isEmpty/isNotEmpty", c.Attribute)
		}
		a := s.attr(c.Attribute)
		if a.WriteOnly {
			// Never stored in state, so it always reads null at delete time.
			return fmt.Errorf("deprovision skipWhen condition on %q references a write-only attribute, which is never in state", c.Attribute)
		}
		if c.Equals != "" || c.NotEquals != "" {
			switch a.Type {
			case "string", "bool", "int", "number":
			default:
				return fmt.Errorf("deprovision skipWhen condition on %q uses equals/notEquals on a %s attribute; they compare scalar values only (use isEmpty/isNotEmpty)", c.Attribute, a.Type)
			}
		}
	}
	return nil
}

// validateAssociation checks a link-only resource is coherent: it needs a way to
// detect the link, and every attribute must be a required + forceNew path
// parameter, since there is no body to update and changing either end means a
// different link. Catching this at startup beats discovering it at apply time.
func (s *ResourceSpec) validateAssociation(seen map[string]bool) error {
	a := s.Association
	if a == nil {
		return nil
	}
	if a.ReadPath == "" {
		return fmt.Errorf("association.readPath is required")
	}
	if a.MemberPath == "" {
		return fmt.Errorf("association.memberPath is required")
	}
	if a.MemberAttribute == "" {
		return fmt.Errorf("association.memberAttribute is required")
	}
	if !seen[a.MemberAttribute] {
		return fmt.Errorf("association.memberAttribute references unknown attribute %q", a.MemberAttribute)
	}
	if s.Endpoint.Update != nil {
		return fmt.Errorf("association resources have nothing to update in place; remove endpoint.update")
	}
	if s.Waiter != nil {
		return fmt.Errorf("association resources are synchronous; remove waiter")
	}
	if s.DataSource || s.DataSourceOnly {
		// A generated data source would GET the link path, which has no GET.
		return fmt.Errorf("association resources cannot expose a data source; read the parent instead")
	}

	params := map[string]bool{}
	for _, p := range (duplosdk.Endpoint{UriBase: s.Endpoint.UriBase}).PathParams() {
		params[p] = true
	}
	// readPath is resolved from the same scope as uriBase, so a placeholder that
	// is not a path parameter silently substitutes to empty — producing a wrong
	// URL that 404s, which reads as "link gone" and recreates the resource on
	// every apply instead of failing with something actionable.
	for _, p := range (duplosdk.Endpoint{UriBase: a.ReadPath}).PathParams() {
		if !params[p] {
			return fmt.Errorf("association.readPath references {%s}, which is not a path parameter of endpoint.uriBase", p)
		}
	}
	for _, at := range s.Attributes {
		if !params[at.Name] {
			return fmt.Errorf("association attribute %q is not a path parameter in endpoint.uriBase", at.Name)
		}
		if !at.Required || !at.ForceNew {
			return fmt.Errorf("association attribute %q must be required + forceNew", at.Name)
		}
		if at.Type != "string" {
			return fmt.Errorf("association attribute %q must be a string", at.Name)
		}
	}
	for p := range params {
		if s.attr(p) == nil {
			return fmt.Errorf("association path parameter {%s} has no matching attribute", p)
		}
	}
	return nil
}

// leafAt resolves a dot-path to a leaf attribute, descending only through plain
// object attributes. A collection of objects is deliberately not traversable: its
// leaves need an index or key in the framework path, which a dot-path cannot carry,
// so allowing it would produce a rule that resolves at startup and then never fires.
// Returns nil when a segment is missing or an intermediate is not an object, so
// either mistake surfaces as a startup error.
func (s *ResourceSpec) leafAt(dotted string) *AttributeSpec {
	segs := strings.Split(dotted, ".")
	cur := s.attr(segs[0])
	for _, seg := range segs[1:] {
		if cur == nil || cur.Type != "object" {
			return nil
		}
		var next *AttributeSpec
		for i := range cur.Attributes {
			if cur.Attributes[i].Name == seg {
				next = &cur.Attributes[i]
				break
			}
		}
		cur = next
	}
	return cur
}

// validateInvalidWhen checks every InvalidWhen rule: the attributes it names must
// exist, each condition must use exactly one operator, numeric operators must
// address a numeric attribute, and the rule must carry a message — without one the
// user gets a plan failure with nothing to act on.
func (s *ResourceSpec) validateInvalidWhen() error {
	numeric := func(a *AttributeSpec) bool { return a.Type == "int" || a.Type == "number" }
	for _, r := range s.InvalidWhen {
		if len(r.When) == 0 {
			return fmt.Errorf("invalidWhen rule has no condition")
		}
		if strings.TrimSpace(r.Message) == "" {
			return fmt.Errorf("invalidWhen rule on %q has no message", r.When[0].Attribute)
		}
		if r.Attribute != "" && s.leafAt(r.Attribute) == nil {
			return fmt.Errorf("invalidWhen references unknown attribute %q", r.Attribute)
		}
		for _, c := range r.When {
			target := s.leafAt(c.Attribute)
			if target == nil {
				return fmt.Errorf("invalidWhen references unknown attribute %q", c.Attribute)
			}
			ops := 0
			for _, set := range []bool{
				c.Equals != "", c.NotEquals != "", c.IsEmpty, c.IsNotEmpty,
				c.GreaterThan != nil, c.LessThan != nil, c.LessThanAttribute != "",
				c.Matches != "", c.NotMatches != "",
			} {
				if set {
					ops++
				}
			}
			for _, pat := range []string{c.Matches, c.NotMatches} {
				if pat == "" {
					continue
				}
				if target.Type != "string" {
					return fmt.Errorf("invalidWhen condition on %q uses matches/notMatches on a %s attribute; only string attributes are supported", c.Attribute, target.Type)
				}
				if _, err := regexp.Compile(pat); err != nil {
					return fmt.Errorf("invalidWhen condition on %q has an invalid pattern %q: %w", c.Attribute, pat, err)
				}
			}
			if ops != 1 {
				return fmt.Errorf("invalidWhen condition on %q must set exactly one operator", c.Attribute)
			}
			if (c.GreaterThan != nil || c.LessThan != nil || c.LessThanAttribute != "") && !numeric(target) {
				return fmt.Errorf("invalidWhen condition on %q uses a numeric operator on a %s attribute", c.Attribute, target.Type)
			}
			if c.LessThanAttribute != "" {
				other := s.leafAt(c.LessThanAttribute)
				if other == nil {
					return fmt.Errorf("invalidWhen references unknown attribute %q", c.LessThanAttribute)
				}
				if !numeric(other) {
					return fmt.Errorf("invalidWhen lessThanAttribute %q is a %s attribute, not numeric", c.LessThanAttribute, other.Type)
				}
			}
		}
	}
	return nil
}

// validatePreservePairs checks every PreserveUnmanagedInto pairing: the source
// must be a top-level string set/list, and the named sibling must exist as a
// computed + noSend attribute of the same type with no apiPath (the engine
// populates it on read and merges it on write, so it is never sent or path-mapped
// on its own).
func validatePreservePairs(attrs []AttributeSpec) error {
	byName := make(map[string]AttributeSpec, len(attrs))
	for _, a := range attrs {
		byName[a.Name] = a
	}
	for _, a := range attrs {
		if a.PreserveUnmanagedInto == "" {
			continue
		}
		if a.Type != "set(string)" && a.Type != "list(string)" {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto is only valid on set(string)/list(string)", a.Name)
		}
		sib, ok := byName[a.PreserveUnmanagedInto]
		if !ok {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto references unknown attribute %q", a.Name, a.PreserveUnmanagedInto)
		}
		if sib.Type != a.Type {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto sibling %q must have the same type (%s)", a.Name, sib.Name, a.Type)
		}
		if !sib.Computed || sib.Required || sib.Optional {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto sibling %q must be computed-only", a.Name, sib.Name)
		}
		if !sib.NoSend {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto sibling %q must set noSend (the engine merges it on write)", a.Name, sib.Name)
		}
		if sib.APIPath != "" || sib.ResponsePath != "" {
			return fmt.Errorf("attribute %q: preserveUnmanagedInto sibling %q must not set apiPath/responsePath (the engine populates it)", a.Name, sib.Name)
		}
	}
	return nil
}

// markPreserveTargets flags each attribute named by a PreserveUnmanagedInto so
// the computed sibling adopts UseStateForUnknown. Must run after validate.
func markPreserveTargets(attrs []AttributeSpec) {
	targets := map[string]bool{}
	for _, a := range attrs {
		if a.PreserveUnmanagedInto != "" {
			targets[a.PreserveUnmanagedInto] = true
		}
	}
	for i := range attrs {
		if targets[attrs[i].Name] {
			attrs[i].preserveTarget = true
		}
	}
}

// validateAttributes checks a list of (possibly nested) attributes and returns
// the set of names seen at this level. It recurses into object attributes.
func validateAttributes(attrs []AttributeSpec) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, a := range attrs {
		if a.Name == "" {
			return nil, fmt.Errorf("attribute with empty name")
		}
		if seen[a.Name] {
			return nil, fmt.Errorf("duplicate attribute %q", a.Name)
		}
		seen[a.Name] = true

		info, err := parseType(a.Type)
		if err != nil {
			return nil, fmt.Errorf("attribute %q: %w", a.Name, err)
		}
		if !a.Required && !a.Optional && !a.Computed {
			return nil, fmt.Errorf("attribute %q must be one of required/optional/computed", a.Name)
		}
		// oneOf/pattern/minLength/maxLength are wired only for a string or a
		// collection of strings (applied per element), so on any other type they
		// would be accepted and silently ignored — validation the spec claims but
		// does not perform. Reject at load instead.
		if a.MaxItems != 0 {
			if !strings.HasPrefix(a.Type, "list(") && !strings.HasPrefix(a.Type, "set(") {
				return nil, fmt.Errorf("attribute %q: maxItems is only valid on a list or set, got %q", a.Name, a.Type)
			}
			if a.MaxItems < 0 {
				return nil, fmt.Errorf("attribute %q: maxItems must be positive, got %d", a.Name, a.MaxItems)
			}
			if a.MinItems > a.MaxItems {
				return nil, fmt.Errorf("attribute %q: minItems %d exceeds maxItems %d", a.Name, a.MinItems, a.MaxItems)
			}
		}
		if len(a.OneOf) > 0 && !isStringOrStringCollection(a.Type) {
			return nil, fmt.Errorf("attribute %q: oneOf is only valid on a string or a list/set/map of strings, got %q", a.Name, a.Type)
		}
		// Note the != 0 rather than > 0: a NEGATIVE bound must reach the checks
		// below, not skip them. Gating on > 0 made the "must be positive" error
		// unreachable unless some other constraint happened to be set too.
		if a.Pattern != "" || a.MaxLength != 0 || a.MinLength != 0 || a.PatternDescription != "" {
			if !isStringOrStringCollection(a.Type) {
				return nil, fmt.Errorf("attribute %q: pattern/minLength/maxLength are only valid on a string or a list/set/map of strings, got %q", a.Name, a.Type)
			}
			if a.PatternDescription != "" && a.Pattern == "" {
				return nil, fmt.Errorf("attribute %q: patternDescription without pattern has nothing to describe", a.Name)
			}
			if a.Pattern != "" {
				if _, err := regexp.Compile(a.Pattern); err != nil {
					return nil, fmt.Errorf("attribute %q: invalid pattern: %w", a.Name, err)
				}
			}
			if a.MaxLength < 0 {
				return nil, fmt.Errorf("attribute %q: maxLength must be positive, got %d", a.Name, a.MaxLength)
			}
			if a.MinLength < 0 {
				return nil, fmt.Errorf("attribute %q: minLength must be positive, got %d", a.Name, a.MinLength)
			}
			if a.MaxLength > 0 && a.MinLength > a.MaxLength {
				return nil, fmt.Errorf("attribute %q: minLength %d exceeds maxLength %d, so no value can satisfy both",
					a.Name, a.MinLength, a.MaxLength)
			}
		}
		if len(a.StableUnlessChanged) > 0 {
			if a.Optional || a.Required || !a.Computed || a.Stable {
				return nil, fmt.Errorf("attribute %q: stableUnlessChanged is only valid on a computed-only attribute without stable", a.Name)
			}
			if a.Type != "string" && !strings.HasPrefix(a.Type, "list(") && !strings.HasPrefix(a.Type, "set(") || strings.Contains(a.Type, "object") {
				return nil, fmt.Errorf("attribute %q: stableUnlessChanged is only supported on string and list/set of primitives", a.Name)
			}
		}
		if a.CaseInsensitive && a.Type != "string" {
			return nil, fmt.Errorf("attribute %q: caseInsensitive is only valid on a string", a.Name)
		}
		if a.ImportAdoptsConfig {
			if !a.ForceNew {
				return nil, fmt.Errorf("attribute %q: importAdoptsConfig only changes how a forceNew attribute replaces; add forceNew or drop it", a.Name)
			}
			if a.Type != "string" && a.Type != "int" && a.Type != "bool" && !strings.HasPrefix(a.Type, "list(") && a.Type != "map(string)" {
				return nil, fmt.Errorf("attribute %q: importAdoptsConfig is only supported on string, int, bool, list and map(string) attributes", a.Name)
			}
		}
		if a.ImmutableOnceTrue {
			if a.Type != "bool" {
				return nil, fmt.Errorf("attribute %q: immutableOnceTrue is only valid on a bool", a.Name)
			}
			if a.ForceNew {
				// RequiresReplace already recreates on any change, so the plan-time
				// rejection would never be reached.
				return nil, fmt.Errorf("attribute %q: immutableOnceTrue is redundant with forceNew", a.Name)
			}
		}
		// filterResponseKeys is applied to a decoded JSON object, so it only means
		// something on a map(string) — on any other type it would be accepted and
		// silently ignored. Nested attributes are rejected because buildStateRaw
		// filters the parent value and then suppresses the duplicate pass inside
		// attrFromResponse (see filterMapKeys); a filtered map that carried its own
		// children would silently lose their filtering.
		if len(a.FilterResponseKeys) > 0 {
			if a.Type != "map(string)" {
				return nil, fmt.Errorf("attribute %q: filterResponseKeys is only valid on a map(string), got %q", a.Name, a.Type)
			}
			if len(a.Attributes) > 0 {
				return nil, fmt.Errorf("attribute %q: filterResponseKeys cannot be combined with nested attributes", a.Name)
			}
			for _, pat := range a.FilterResponseKeys {
				if pat == "" {
					return nil, fmt.Errorf("attribute %q: filterResponseKeys contains an empty pattern", a.Name)
				}
			}
		}
		if len(a.ReservedKeyPrefixes) > 0 && a.Type != "map(string)" {
			return nil, fmt.Errorf("attribute %q: reservedKeyPrefixes is only valid on a map(string), got %q", a.Name, a.Type)
		}
		if a.SendFromState {
			if !a.Computed {
				return nil, fmt.Errorf("attribute %q: sendFromState is only valid on a computed attribute", a.Name)
			}
			if a.NoSend {
				return nil, fmt.Errorf("attribute %q: sendFromState and noSend are contradictory", a.Name)
			}
			if a.Required || a.Optional {
				return nil, fmt.Errorf("attribute %q: sendFromState is redundant on a required/optional attribute, which is already sent", a.Name)
			}
			if a.CreateOnly {
				// A sendFromState value comes from prior state, and on create there is
				// none — so createOnly would confine the field to the one verb where it
				// can never have a value, and it would never be sent at all.
				return nil, fmt.Errorf("attribute %q: sendFromState and createOnly cannot be combined — "+
					"the value is only known after create, so it would never be sent", a.Name)
			}
		}
		if a.UpdateBoolTrueValue != "" {
			if a.Type != "string" {
				return nil, fmt.Errorf("attribute %q: updateBoolTrueValue requires a string type", a.Name)
			}
			if a.UpdatePath == "" {
				return nil, fmt.Errorf("attribute %q: updateBoolTrueValue requires updatePath", a.Name)
			}
		}
		if a.StringBool {
			if a.Type != "bool" {
				return nil, fmt.Errorf("attribute %q: stringBool requires a bool type, got %q", a.Name, a.Type)
			}
			if a.UpdateBoolTrueValue != "" {
				return nil, fmt.Errorf("attribute %q: stringBool and updateBoolTrueValue are mutually exclusive — "+
					"both rewrite the wire representation of the same value", a.Name)
			}
		}
		if a.NormalizeTimestamp {
			if a.Type != "string" {
				return nil, fmt.Errorf("attribute %q: normalizeTimestamp requires a string type, got %q", a.Name, a.Type)
			}
			if a.Required || a.Optional {
				return nil, fmt.Errorf("attribute %q: normalizeTimestamp is only valid on a computed-only attribute — "+
					"rewriting a user-set value would make state disagree with the plan", a.Name)
			}
		}
		if len(a.EquivalentResponseValues) > 0 {
			if a.Type != "string" {
				return nil, fmt.Errorf("attribute %q: equivalentResponseValues requires a string type, got %q", a.Name, a.Type)
			}
			if !a.Required && !a.Optional {
				return nil, fmt.Errorf("attribute %q: equivalentResponseValues is only valid on a user-settable attribute — "+
					"a computed-only value has no configured form to keep", a.Name)
			}
			for k, vs := range a.EquivalentResponseValues {
				if k == "" || len(vs) == 0 {
					return nil, fmt.Errorf("attribute %q: equivalentResponseValues needs a non-empty key and at least one value", a.Name)
				}
				if len(a.OneOf) > 0 && !slices.Contains(a.OneOf, k) {
					return nil, fmt.Errorf("attribute %q: equivalentResponseValues key %q is not one of its oneOf values", a.Name, k)
				}
				for _, v := range vs {
					if v == "" || v == k {
						return nil, fmt.Errorf("attribute %q: equivalentResponseValues[%q] must list non-empty values other than the key", a.Name, k)
					}
				}
			}
		}
		if a.MapValuePath != "" && a.Type != "map(string)" {
			return nil, fmt.Errorf("attribute %q: mapValuePath is only valid on map(string), got %q", a.Name, a.Type)
		}
		if a.MapDropWhenTrue != "" && a.MapValuePath == "" {
			return nil, fmt.Errorf("attribute %q: mapDropWhenTrue requires mapValuePath — "+
				"the flag lives inside the wrapped entry that mapValuePath unwraps", a.Name)
		}
		if a.OrderByKey != "" {
			if a.Type != "list(object)" {
				return nil, fmt.Errorf("attribute %q: orderByKey is only valid on list(object)", a.Name)
			}
			var keyAttr *AttributeSpec
			for i := range a.Attributes {
				if a.Attributes[i].Name == a.OrderByKey {
					keyAttr = &a.Attributes[i]
					break
				}
			}
			if keyAttr == nil {
				return nil, fmt.Errorf("attribute %q: orderByKey references unknown nested attribute %q", a.Name, a.OrderByKey)
			}
			if keyAttr.Type != "string" {
				return nil, fmt.Errorf("attribute %q: orderByKey nested attribute %q must be a string", a.Name, a.OrderByKey)
			}
		}
		if a.MatchByKey != "" {
			if a.Type != "list(object)" {
				return nil, fmt.Errorf("attribute %q: matchByKey is only valid on list(object)", a.Name)
			}
			if a.OrderByKey != "" {
				return nil, fmt.Errorf("attribute %q: matchByKey and orderByKey are mutually exclusive", a.Name)
			}
			keyAttr := findAttr(a.Attributes, a.MatchByKey)
			if keyAttr == nil {
				return nil, fmt.Errorf("attribute %q: matchByKey references unknown nested attribute %q", a.Name, a.MatchByKey)
			}
			if keyAttr.Type != "string" || !keyAttr.Required {
				return nil, fmt.Errorf("attribute %q: matchByKey nested attribute %q must be a required string", a.Name, a.MatchByKey)
			}
		}
		if info.elem == "object" {
			if len(a.Attributes) == 0 {
				return nil, fmt.Errorf("object attribute %q requires nested attributes", a.Name)
			}
			for _, na := range a.Attributes {
				if len(na.EquivalentResponseValues) > 0 {
					return nil, fmt.Errorf("attribute %q.%q: equivalentResponseValues is only supported on a top-level attribute", a.Name, na.Name)
				}
			}
			if _, err := validateAttributes(a.Attributes); err != nil {
				return nil, err
			}
		} else if len(a.Attributes) > 0 {
			return nil, fmt.Errorf("attribute %q has nested attributes but is not an object type", a.Name)
		}
	}
	return seen, nil
}

// checkPathParams verifies every path parameter the resource's endpoint
// requires maps to a string attribute in the spec. Called at startup once the
// endpoint is known, so a path/schema mismatch fails loudly before serving.
func (s *ResourceSpec) checkPathParams(params []string) error {
	for _, p := range params {
		a := s.attr(p)
		if a == nil {
			return fmt.Errorf("endpoint path references unknown attribute {%s}", p)
		}
		if a.Type != "string" {
			return fmt.Errorf("path parameter {%s} must be a string attribute", p)
		}
	}
	return nil
}

// isStringOrStringCollection reports whether a spec type can carry string
// constraints: a string, or a list/set/map whose elements are strings (where
// the constraints apply per element, see primitiveCollectionSchema).
func isStringOrStringCollection(t string) bool {
	switch t {
	case "string", "list(string)", "set(string)", "map(string)":
		return true
	}
	return false
}

// checkDuplicateKeys rejects a JSON document that repeats a key within one
// object. encoding/json silently keeps the last value, so a duplicate (easy to
// produce when two branches add the same flag and git merges them as text)
// would otherwise load without notice, and a later edit to one copy could be
// shadowed by the other.
func checkDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	type frame struct {
		object bool
		keys   map[string]bool
		expect bool // next string token in an object is a key
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{', '[':
				if top != nil && top.object {
					top.expect = true
				}
				stack = append(stack, &frame{object: t == '{', keys: map[string]bool{}, expect: t == '{'})
			case '}', ']':
				stack = stack[:len(stack)-1]
			}
		case string:
			if top != nil && top.object && top.expect {
				if top.keys[t] {
					return fmt.Errorf("duplicate key %q in one object (offset %d)", t, dec.InputOffset())
				}
				top.keys[t] = true
				top.expect = false
				continue
			}
			if top != nil && top.object {
				top.expect = true
			}
		default:
			if top != nil && top.object {
				top.expect = true
			}
		}
	}
}

// StateUpgradeStep moves stored state from FromVersion to FromVersion+1 with
// declarative operations on top-level attributes, applied in this order:
// Renames, ToNumber, ToString, Drop.
type StateUpgradeStep struct {
	FromVersion int64             `json:"fromVersion"`
	Renames     map[string]string `json:"renames,omitempty"`  // old name -> new name
	ToNumber    []string          `json:"toNumber,omitempty"` // string values parsed as numbers ("" -> null)
	ToString    []string          `json:"toString,omitempty"` // numbers/bools formatted as strings
	Drop        []string          `json:"drop,omitempty"`     // attributes removed from the schema
}

func (st StateUpgradeStep) apply(m map[string]any) error {
	for oldName, newName := range st.Renames {
		if v, ok := m[oldName]; ok {
			if _, clash := m[newName]; !clash || m[newName] == nil {
				m[newName] = v
			}
			delete(m, oldName)
		}
	}
	for _, n := range st.ToNumber {
		switch v := m[n].(type) {
		case string:
			if strings.TrimSpace(v) == "" {
				m[n] = nil
				continue
			}
			num := json.Number(strings.TrimSpace(v))
			if _, err := num.Float64(); err != nil {
				return fmt.Errorf("attribute %q: %q is not a number", n, v)
			}
			m[n] = num
		case nil, json.Number:
		default:
			return fmt.Errorf("attribute %q: cannot convert %T to a number", n, v)
		}
	}
	for _, n := range st.ToString {
		switch v := m[n].(type) {
		case json.Number:
			m[n] = v.String()
		case bool:
			m[n] = strconv.FormatBool(v)
		case nil, string:
		default:
			return fmt.Errorf("attribute %q: cannot convert %T to a string", n, v)
		}
	}
	for _, n := range st.Drop {
		delete(m, n)
	}
	return nil
}

// validateStateUpgrades checks SchemaVersion/StateUpgrades against the
// attribute names (seen = top-level names).
func (s *ResourceSpec) validateStateUpgrades(seen map[string]bool) error {
	if s.SchemaVersion < 0 {
		return fmt.Errorf("schemaVersion must not be negative")
	}
	from := map[int64]bool{}
	for _, st := range s.StateUpgrades {
		if st.FromVersion < 0 || st.FromVersion >= s.SchemaVersion {
			return fmt.Errorf("stateUpgrades: fromVersion %d must be in [0, schemaVersion %d)", st.FromVersion, s.SchemaVersion)
		}
		if from[st.FromVersion] {
			return fmt.Errorf("stateUpgrades: fromVersion %d listed twice", st.FromVersion)
		}
		from[st.FromVersion] = true
		for _, n := range st.Renames {
			if !seen[n] {
				return fmt.Errorf("stateUpgrades %d: renames target %q is not an attribute", st.FromVersion, n)
			}
		}
		for _, n := range append(append([]string{}, st.ToNumber...), st.ToString...) {
			if !seen[n] {
				return fmt.Errorf("stateUpgrades %d: %q is not an attribute", st.FromVersion, n)
			}
		}
		for _, n := range st.Drop {
			if seen[n] {
				return fmt.Errorf("stateUpgrades %d: drop %q, but it is still an attribute", st.FromVersion, n)
			}
		}
	}
	if len(s.StateUpgrades) > 0 && s.SchemaVersion == 0 {
		return fmt.Errorf("stateUpgrades needs schemaVersion > 0")
	}
	return nil
}

// validateWriteOnly checks each WriteOnly attribute and its VersionAttribute.
// The constraints mirror what keeps the secret out of state: request paths
// only, never computed or defaulted, top-level (the request is built from the
// config's top-level values), and a resource whose updates send a full body.
// validateDataSourceResponsePaths rejects a dataSourceResponsePaths that the
// engine would silently ignore: on a spec without a data source, on a nested
// attribute (only top-level attributes are overridden), on a write-only
// attribute (never read back anywhere), or with an empty path.
func (s *ResourceSpec) validateDataSourceResponsePaths() error {
	var nested func(attrs []AttributeSpec) error
	nested = func(attrs []AttributeSpec) error {
		for _, a := range attrs {
			if len(a.DataSourceResponsePaths) > 0 {
				return fmt.Errorf("attribute %q: dataSourceResponsePaths is only supported on top-level attributes", a.Name)
			}
			if err := nested(a.Attributes); err != nil {
				return err
			}
		}
		return nil
	}
	for _, a := range s.Attributes {
		if err := nested(a.Attributes); err != nil {
			return err
		}
		if len(a.DataSourceResponsePaths) == 0 {
			continue
		}
		if !s.DataSource && !s.DataSourceOnly {
			return fmt.Errorf("attribute %q: dataSourceResponsePaths requires dataSource or dataSourceOnly", a.Name)
		}
		if a.WriteOnly {
			return fmt.Errorf("attribute %q: dataSourceResponsePaths is not supported on a writeOnly attribute", a.Name)
		}
		for _, p := range a.DataSourceResponsePaths {
			if p == "" {
				return fmt.Errorf("attribute %q: dataSourceResponsePaths has an empty path", a.Name)
			}
		}
	}
	return nil
}

func (s *ResourceSpec) validateWriteOnly() error {
	var nested func(attrs []AttributeSpec) error
	nested = func(attrs []AttributeSpec) error {
		for _, a := range attrs {
			if a.WriteOnly || a.VersionAttribute != "" {
				return fmt.Errorf("attribute %q: writeOnly is supported on top-level attributes only", a.Name)
			}
			if a.WriteOnlyInto != "" {
				return fmt.Errorf("attribute %q: writeOnlyInto requires writeOnly, which is supported on top-level attributes only", a.Name)
			}
			if err := nested(a.Attributes); err != nil {
				return err
			}
		}
		return nil
	}
	intoTargets := map[string]string{}
	for _, a := range s.Attributes {
		if err := nested(a.Attributes); err != nil {
			return err
		}
		if a.WriteOnlyInto != "" && !a.WriteOnly {
			return fmt.Errorf("attribute %q: writeOnlyInto requires writeOnly", a.Name)
		}
		if (a.VersionAttribute != "" || a.SendOnEveryUpdate || a.ResendWhenOmitted) && !a.WriteOnly {
			return fmt.Errorf("attribute %q: versionAttribute, sendOnEveryUpdate and resendWhenOmitted require writeOnly", a.Name)
		}
		if a.ResendWhenOmitted && !s.MergeUpdateIntoCurrent {
			return fmt.Errorf("attribute %q: resendWhenOmitted requires mergeUpdateIntoCurrent", a.Name)
		}
		if !a.WriteOnly {
			continue
		}
		if a.WriteOnlyInto != "" {
			if err := s.validateWriteOnlyInto(a); err != nil {
				return err
			}
			if prev, dup := intoTargets[a.WriteOnlyInto]; dup {
				return fmt.Errorf("attribute %q: writeOnlyInto target %q is already targeted by %q; one write-only map per target", a.Name, a.WriteOnlyInto, prev)
			}
			intoTargets[a.WriteOnlyInto] = a.Name
		} else if a.Type == "map(string)" {
			return fmt.Errorf("attribute %q: writeOnly on type map(string) requires writeOnlyInto", a.Name)
		}
		switch {
		case a.Type != "string" && a.WriteOnlyInto == "":
			return fmt.Errorf("attribute %q: writeOnly requires type string (or map(string) with writeOnlyInto)", a.Name)
		case !a.Optional || a.Required || a.Computed || a.Default != nil:
			return fmt.Errorf("attribute %q: writeOnly must be optional, not required, computed or defaulted", a.Name)
		case a.APIPath != "" || len(a.responsePathList()) > 0:
			return fmt.Errorf("attribute %q: writeOnly takes request paths only (createPath/updatePath/requestPath), never apiPath or a response path", a.Name)
		case a.WriteOnlyInto == "" && a.effectiveCreatePath() == "":
			return fmt.Errorf("attribute %q: writeOnly needs a createPath or requestPath", a.Name)
		case a.NoSend || a.SendFromState || a.UpdateIntent != nil || a.PreserveUnmanagedInto != "":
			return fmt.Errorf("attribute %q: writeOnly cannot be combined with noSend, sendFromState, updateIntent or preserveUnmanagedInto", a.Name)
		case s.SingleIntentUpdate != nil:
			return fmt.Errorf("attribute %q: writeOnly is not supported with singleIntentUpdate", a.Name)
		case a.VersionAttribute == "":
			return fmt.Errorf("attribute %q: writeOnly requires versionAttribute", a.Name)
		}
		v := findAttr(s.Attributes, a.VersionAttribute)
		if v == nil {
			return fmt.Errorf("attribute %q: versionAttribute %q is not an attribute", a.Name, a.VersionAttribute)
		}
		if v.Type != "int" || !v.Optional || v.Required || v.Computed || v.Default != nil || v.ForceNew {
			return fmt.Errorf("attribute %q: versionAttribute %q must be an optional int, not computed, defaulted or forceNew", a.Name, v.Name)
		}
		if v.APIPath != "" || v.RequestPath != "" || v.CreatePath != "" || v.UpdatePath != "" || len(v.responsePathList()) > 0 {
			return fmt.Errorf("attribute %q: versionAttribute %q must have no paths; it lives only in config and state", a.Name, v.Name)
		}
	}
	return nil
}

// validateWriteOnlyInto checks a writeOnly attribute's writeOnlyInto: the
// attribute is a map(string) with no request paths of its own and no other
// update mode, and the named target is a top-level attribute (exact Terraform
// name, no case folding or trimming) with the standard DuploAI credential
// shape the engine writes into: a list(object) with a string child `name`, or
// an object; a list(object) child `credential_fields` with a string child
// `key`, a string child `value` that is preserveOnEmptyResponse and not
// required, and a bool child `is_sensitive` that is not stringBool. Whether
// the built request body really carries the target is checked at apply time,
// before any HTTP call, with an error naming the map key.
func (s *ResourceSpec) validateWriteOnlyInto(a AttributeSpec) error {
	into := a.WriteOnlyInto
	bad := func(format string, args ...any) error {
		return fmt.Errorf("attribute %q: writeOnlyInto "+format, append([]any{a.Name}, args...)...)
	}
	if a.Type != "map(string)" {
		return bad("requires type map(string), got %q", a.Type)
	}
	for _, c := range []struct {
		set  bool
		name string
	}{
		{a.CreatePath != "", "createPath"},
		{a.UpdatePath != "", "updatePath"},
		{a.RequestPath != "", "requestPath"},
		{a.SendOnEveryUpdate, "sendOnEveryUpdate"},
		{a.ResendWhenOmitted, "resendWhenOmitted"},
		{s.MergeUpdateIntoCurrent, "mergeUpdateIntoCurrent"},
	} {
		if c.set {
			return bad("cannot be combined with %s", c.name)
		}
	}
	if strings.TrimSpace(into) == "" {
		return bad("needs the name of a top-level attribute, got a blank string")
	}
	target := findAttr(s.Attributes, into)
	if target == nil {
		return bad("target %q is not a top-level attribute", into)
	}
	switch target.Type {
	case "list(object)":
		if n := findAttr(target.Attributes, "name"); n == nil || n.Type != "string" {
			return bad("list(object) target %q needs a string child \"name\" to match credentials by", into)
		}
	case "object":
	default:
		return bad("target %q must be a list(object) or object attribute, got %q", into, target.Type)
	}
	fields := findAttr(target.Attributes, "credential_fields")
	if fields == nil || fields.Type != "list(object)" {
		return bad("target %q needs a list(object) child \"credential_fields\"", into)
	}
	if k := findAttr(fields.Attributes, "key"); k == nil || k.Type != "string" {
		return bad("%s.credential_fields needs a string child \"key\"", into)
	}
	leaf := findAttr(fields.Attributes, "value")
	switch {
	case leaf == nil || leaf.Type != "string":
		return bad("%s.credential_fields needs a string child \"value\"", into)
	case !leaf.PreserveOnEmptyResponse:
		return bad("%s.credential_fields.value must be preserveOnEmptyResponse so the redacted read keeps it null", into)
	case leaf.Required:
		return bad("%s.credential_fields.value must not be required: a field set by the write-only map leaves it null in config", into)
	}
	flag := findAttr(fields.Attributes, "is_sensitive")
	switch {
	case flag == nil || flag.Type != "bool":
		return bad("%s.credential_fields needs a bool child \"is_sensitive\"", into)
	case flag.StringBool:
		// The engine sends a stringBool bool as the string "true"/"false"; the
		// injector writes a JSON bool, so the element shapes would disagree.
		return bad("%s.credential_fields.is_sensitive must not be stringBool: the injected flag is a JSON bool", into)
	}
	return nil
}
