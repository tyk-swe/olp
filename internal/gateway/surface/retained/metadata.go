package retained

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/retainedapi"
	"github.com/tyk-swe/olp/internal/routing"
)

type retainedMetadata struct {
	UpstreamModel    string             `json:"upstream_model"`
	ContractRevision string             `json:"contract_revision"`
	ServingModel     string             `json:"serving_model,omitempty"`
	NoCachedTools    bool               `json:"no_cached_tools,omitempty"`
	MemoryTier       string             `json:"memory_tier,omitempty"`
	AuthorizedModels *[]string          `json:"authorized_models,omitempty"`
	ServingModels    *map[string]string `json:"serving_models,omitempty"`
}

type retainedControls struct {
	pin      *kernel.Pin
	route    *routing.Route
	owner    string
	endpoint retainedapi.Endpoint
	root     oif.Value
	parent   *resources.Resource
}

// retainedInputMetadata validates controls which can spend under the pinned
// credential. Only the resulting model identities and billing dimensions are
// retained; native source content and grader definitions remain provider-side.
func retainedInputMetadata(p *kernel.Pin, route *routing.Route, owner string, e retainedapi.Endpoint, source oif.Document, parent *resources.Resource) (retainedMetadata, error) {
	c := retainedControls{pin: p, route: route, owner: owner, endpoint: e, root: source.Root(), parent: parent}
	serving, noCachedTools, err := c.contextCache()
	if err != nil {
		return retainedMetadata{}, err
	}
	fileTier, err := c.containerFile()
	if err != nil {
		return retainedMetadata{}, err
	}
	for _, check := range []func() error{c.submissionMetadata, c.tuningMethod, c.cloudTuning, c.cacheExpiry} {
		if err := check(); err != nil {
			return retainedMetadata{}, err
		}
	}
	authorized, servingModels, err := c.evaluation()
	if err != nil {
		return retainedMetadata{}, err
	}
	containerTier, err := c.container()
	if err != nil {
		return retainedMetadata{}, err
	}
	tier := fileTier
	if containerTier != "" {
		tier = containerTier
	}
	return retainedMetadata{
		UpstreamModel:    p.Model,
		ContractRevision: retainedapi.Revision,
		ServingModel:     serving,
		NoCachedTools:    noCachedTools,
		MemoryTier:       tier,
		AuthorizedModels: authorized,
		ServingModels:    servingModels,
	}, nil
}

func (c retainedControls) creates(kind string) bool {
	return c.endpoint.Kind == kind && c.endpoint.Action == "create"
}

func (c retainedControls) contextCache() (string, bool, error) {
	if c.endpoint.Kind != "context_cache" {
		return "", false, nil
	}
	serving := c.pin.Provider.Connector().Model(c.pin.Model)
	if c.endpoint.Action != "create" {
		return serving, false, nil
	}
	if tools, present := c.root.Lookup("tools"); present && tools.Kind() != oif.Null && (tools.Kind() != oif.Array || len(tools.Elements()) != 0) {
		return "", false, errors.New("cached tools are unsupported; declare supported client tools on each generation request")
	}
	for _, field := range []string{"toolConfig", "tool_config"} {
		if config, present := c.root.Lookup(field); present && config.Kind() != oif.Null {
			return "", false, errors.New("cached tool configuration has no qualified generation contract")
		}
	}
	return serving, true, nil
}

func (c retainedControls) containerFile() (string, error) {
	if !c.creates("container_file") {
		return "", nil
	}
	var pins struct {
		Tier string `json:"memory_tier"`
	}
	if c.parent == nil || json.Unmarshal(c.parent.Metadata, &pins) != nil || pins.Tier == "" {
		return "", resources.ErrContract
	}
	return pins.Tier, nil
}

func (c retainedControls) submissionMetadata() error {
	metadata, present := c.root.Lookup("metadata")
	if !present || metadata.Kind() == oif.Null {
		return nil
	}
	if metadata.Kind() != oif.Object {
		return errors.New("metadata must be an object")
	}
	for _, field := range retainedSubmissionFields() {
		if _, reserved := metadata.Lookup(field); reserved {
			return errors.New("gateway submission metadata is reserved for resource correlation")
		}
	}
	return nil
}

func (c retainedControls) tuningMethod() error {
	if !c.creates("fine_tuning_job") {
		return nil
	}
	method, present := c.root.Lookup("method")
	if !present || method.Kind() == oif.Null {
		return nil
	}
	kind, _ := method.Lookup("type")
	text, _ := kind.Text()
	if text != "supervised" && text != "dpo" {
		return errors.New("this tuning method has no supported training-token settlement contract")
	}
	return nil
}

func (c retainedControls) cloudTuning() error {
	if !c.creates("vertex_tuning_job") {
		return nil
	}
	if err := c.tuningLabels(); err != nil {
		return err
	}
	if err := c.tuningDatasets(); err != nil {
		return err
	}
	// Custom model weights and additional remote datasets or evaluation
	// sources need their own owner-bound source contracts.
	for _, field := range c.root.Members() {
		if slices.Contains([]string{"customBaseModel", "distillationSpec", "preferenceOptimizationSpec", "evaluationConfig"}, field.Name) && field.Value.Kind() != oif.Null {
			return errors.New("only the route's base model and configured supervised datasets are supported")
		}
	}
	return nil
}

func (c retainedControls) tuningLabels() error {
	labels, present := c.root.Lookup("labels")
	if !present || labels.Kind() == oif.Null {
		return nil
	}
	if labels.Kind() != oif.Object {
		return resources.ErrContract
	}
	for _, name := range retainedSubmissionFields() {
		if _, reserved := labels.Lookup(name); reserved {
			return errors.New("gateway submission labels are reserved")
		}
	}
	return nil
}

func (c retainedControls) tuningDatasets() error {
	data, _ := c.root.Lookup("supervisedTuningSpec")
	training, _ := data.Lookup("trainingDatasetUri")
	uri, ok := training.Text()
	if !ok || !c.pin.Provider.Connector().AllowsTuningDataset(uri) {
		return errors.New("training dataset is outside the connection's configured URI prefixes")
	}
	validation, present := data.Lookup("validationDatasetUri")
	if !present || validation.Kind() == oif.Null {
		return nil
	}
	uri, ok = validation.Text()
	if !ok || !c.pin.Provider.Connector().AllowsTuningDataset(uri) {
		return errors.New("validation dataset is outside the connection's configured URI prefixes")
	}
	return nil
}

func (c retainedControls) cacheExpiry() error {
	if c.endpoint.Kind != "context_cache" || c.endpoint.Action != "patch" {
		return nil
	}
	if len(c.root.Members()) == 0 {
		return errors.New("cache expiration update must not be empty")
	}
	for _, field := range c.root.Members() {
		if field.Name != "ttl" && field.Name != "expireTime" && field.Name != "expire_time" {
			return errors.New("only cache expiration can be updated")
		}
	}
	return nil
}

func (c retainedControls) container() (string, error) {
	if !c.creates("container") {
		return "", nil
	}
	if _, present := c.root.Lookup("metadata"); present {
		return "", errors.New("the pinned container API does not accept metadata")
	}
	value, present := c.root.Lookup("memory_limit")
	if !present {
		return resources.DefaultRetainedContainerMemoryTier, nil
	}
	tier, ok := value.Text()
	if !ok || !resources.ValidRetainedContainerMemoryTier(tier) {
		return "", errors.New("unsupported container memory tier")
	}
	return tier, nil
}

func (c retainedControls) evaluation() (*[]string, *map[string]string, error) {
	if c.endpoint.Operation != "eval" {
		return nil, nil, nil
	}
	if c.endpoint.Kind == "eval" && c.endpoint.Action == "update" {
		for _, field := range c.root.Members() {
			if field.Name != "name" && field.Name != "metadata" {
				return nil, nil, errors.New("only evaluation name and metadata can be updated")
			}
		}
	}
	prior, err := c.priorGraders()
	if err != nil {
		return nil, nil, err
	}
	if err := validateEvalSource(c.root, c.endpoint); err != nil {
		return nil, nil, err
	}
	models, err := c.declaredModels(prior)
	if err != nil {
		return nil, nil, err
	}
	for _, model := range models {
		if !retainedEvalModelAllowed(c.pin, c.route, c.owner, model) {
			return nil, nil, resources.ErrContract
		}
	}
	serving, err := c.servingModels(models)
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(models)
	return &models, &serving, nil
}

func (c retainedControls) priorGraders() ([]string, error) {
	e := c.endpoint
	if (e.Kind != "eval_run" || e.Action != "create") && (e.Kind != "eval" || e.Action != "update") {
		return nil, nil
	}
	if c.parent == nil || c.parent.Kind != "eval" {
		return nil, resources.ErrContract
	}
	var prior struct {
		Models        []string          `json:"authorized_models"`
		ServingModels map[string]string `json:"serving_models"`
	}
	if json.Unmarshal(c.parent.Metadata, &prior) != nil {
		return nil, resources.ErrContract
	}
	if prior.Models == nil {
		return nil, errors.New("this evaluation definition has no qualified grader authority; recreate it before starting new runs")
	}
	for _, model := range prior.Models {
		native := c.pin.Provider.Connector().Model(model)
		pinned, present := prior.ServingModels[model]
		if present && pinned != native || !present && native != model {
			return nil, errors.New("this evaluation definition has no compatible native grader binding; recreate it before starting new runs")
		}
	}
	return prior.Models, nil
}

func (c retainedControls) declaredModels(prior []string) ([]string, error) {
	models := append([]string{}, prior...)
	err := walkRetainedEvalModels(c.root, "", func(_ string, model string) error {
		if !retainedEvalModelAllowed(c.pin, c.route, c.owner, model) {
			return errors.New("evaluation model is not authorized on this connection and route")
		}
		if !slices.Contains(models, model) {
			models = append(models, model)
		}
		return nil
	})
	return models, err
}

func (c retainedControls) servingModels(models []string) (map[string]string, error) {
	serving := map[string]string{}
	seenNative := map[string]bool{}
	for _, model := range models {
		native := c.pin.Provider.Connector().Model(model)
		if seenNative[native] {
			return nil, errors.New("evaluation aliases must have distinct native models for usage attribution")
		}
		seenNative[native] = true
		serving[model] = native
	}
	return serving, nil
}
