package codexprofile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/codexcatalog"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/envutil"
)

const (
	ErrorProfileRevisionUnavailable  = "profile_revision_unavailable"
	ErrorProfileDefinitionIncomplete = "profile_definition_incomplete"
	ErrorProfileSecretMissing        = "profile_secret_missing"
	ErrorOAuthMissing                = "oauth_missing"
	ErrorManagedModelCatalogMissing  = "managed_model_catalog_missing"
)

type RuntimeResolver struct {
	APIProfiles             []config.CodexAPIProfileRecord
	ModelProviders          []config.ModelProviderConfig
	Preference              func(state.CodexContextPreferenceRef) (state.ProfileContextPreference, bool)
	OAuthState              *state.CodexOAuthProfileState
	Native                  state.CodexNativeConnectionEvidence
	ReservedProviderIDs     []string
	NativeProviderEnvKeys   []string
	NativeConfigProbeFailed bool
	CapabilitySet           string
	CapabilityErrorCode     string
	CapabilityErrorStage    string
	ManagedModelCatalogDir  string
}

type RuntimeProjection struct {
	Connection state.CodexConnectionContract
	Thread     state.CodexThreadPolicy
	Launch     SecretLaunchMaterial
}

type SecretLaunchMaterial struct {
	CLIOverrides   []string
	ClearedEnvKeys []string
	SecretChildEnv []string
	ManagedFiles   []LaunchManagedFile
}

type LaunchManagedFile struct {
	Path    string
	Content []byte
}

func (SecretLaunchMaterial) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("codex secret launch material cannot be serialized")
}

func ApplyLaunchMaterial(baseEnv, baseArgs []string, material SecretLaunchMaterial) ([]string, []string) {
	env := envutil.RemoveFold(baseEnv, material.ClearedEnvKeys...)
	for _, entry := range material.SecretChildEnv {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		env = envutil.UpsertFold(env, key, value)
	}
	args := append(append([]string{}, baseArgs...), material.CLIOverrides...)
	return env, args
}

func EnsureLaunchManagedFiles(material SecretLaunchMaterial) error {
	for _, file := range material.ManagedFiles {
		if err := ensureLaunchManagedFile(file); err != nil {
			return err
		}
	}
	return nil
}

func ensureLaunchManagedFile(file LaunchManagedFile) error {
	path := filepath.Clean(strings.TrimSpace(file.Path))
	if path == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("managed launch file path must be absolute")
	}
	if len(file.Content) == 0 {
		return fmt.Errorf("managed launch file %q has empty content", path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create managed launch file dir: %w", err)
	}
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, file.Content) {
		return nil
	}
	if err := atomicfile.Write(path, file.Content, 0o600); err != nil {
		return fmt.Errorf("replace managed launch file: %w", err)
	}
	return nil
}

type RuntimeError struct {
	Code  string
	Stage string
}

func (e *RuntimeError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Stage) != "" {
		return e.Code + ": " + e.Stage
	}
	return e.Code
}

func RuntimeErrorCode(err error) string {
	var runtimeErr *RuntimeError
	if errors.As(err, &runtimeErr) && runtimeErr != nil {
		return runtimeErr.Code
	}
	return ""
}

func RuntimeErrorStage(err error) string {
	var runtimeErr *RuntimeError
	if errors.As(err, &runtimeErr) && runtimeErr != nil {
		return strings.TrimSpace(runtimeErr.Stage)
	}
	return ""
}

func (r RuntimeResolver) Resolve(ref state.CodexAdmissionRef) (RuntimeProjection, error) {
	profileID := strings.TrimSpace(ref.ProfileRef.ID)
	if profileID == "" || ref.ProfileRef.Revision == 0 || ref.ContextPreferenceRef.ProfileID != profileID || ref.ContextPreferenceRef.Revision == 0 {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}
	capabilitySet := strings.TrimSpace(r.CapabilitySet)
	if profileID == state.OAuthCodexProfileID {
		return r.resolveOAuth(ref, capabilitySet)
	}
	if capabilitySet != CodexProfileCapabilitySetV1 {
		code := strings.TrimSpace(r.CapabilityErrorCode)
		if code == "" {
			code = ErrorCodexCapabilityUnsupported
		}
		return RuntimeProjection{}, runtimeErrorWithStage(code, r.CapabilityErrorStage)
	}
	preference, ok := r.resolvePreference(ref.ContextPreferenceRef)
	if !ok {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}

	var projection RuntimeProjection
	switch profileID {
	case state.NativeCodexProfileID:
		projection, ok = r.resolveNative(ref, preference, capabilitySet)
	default:
		profile, found := findAPIProfileRevision(r.APIProfiles, ref.ProfileRef)
		if !found {
			return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
		}
		switch profile.Kind {
		case state.CodexProfileKindOAuth:
			return r.resolveDerivedOAuth(ref, profile, preference, capabilitySet)
		case state.CodexProfileKindNative:
			return r.resolveDerivedNative(ref, profile, preference, capabilitySet)
		default:
			return r.resolveAPIProfile(ref, profile, preference, capabilitySet)
		}
	}
	if !ok {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}
	return projection, nil
}

func (r RuntimeResolver) resolvePreference(ref state.CodexContextPreferenceRef) (state.ProfileContextPreference, bool) {
	if r.Preference == nil {
		return state.ProfileContextPreference{}, false
	}
	preference, ok := r.Preference(ref)
	if !ok || preference.ProfileID != ref.ProfileID || preference.Revision != ref.Revision {
		return state.ProfileContextPreference{}, false
	}
	return preference, true
}

func (r RuntimeResolver) resolveAPIProfile(ref state.CodexAdmissionRef, profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference, capabilitySet string) (RuntimeProjection, error) {
	resolved, provider, status := config.ResolveCodexProfileSecret(config.AppConfig{ModelProviders: r.ModelProviders}, profile)
	if status != "" {
		switch status {
		case ErrorProfileSecretMissing:
			return RuntimeProjection{}, runtimeError(ErrorProfileSecretMissing)
		default:
			return RuntimeProjection{}, runtimeError(ErrorProfileDefinitionIncomplete)
		}
	}
	profile = resolved
	connGen := profile.ConnectionGeneration
	if provider != nil {
		connGen += provider.ConnectionGeneration
	}

	providerID := availableInternalProviderID(profile.ID, r.ReservedProviderIDs)
	connection := state.CodexConnectionContract{
		ProfileRef:           ref.ProfileRef,
		ConnectionGeneration: connGen,
		Kind:                 state.CodexProfileKindAPI,
		ModelProviderID:      providerID,
		ModelEndpointID:      profile.BaseURL,
		CapabilitySet:        capabilitySet,
	}
	connection.ConnectionContractID = connectionContractID(connection)
	thread := explicitAPIThreadPolicy(profile, preference)
	thread.ThreadPolicyID = threadPolicyID(ref, thread)
	prefix := "model_providers." + providerID
	launch := SecretLaunchMaterial{
		CLIOverrides: []string{
			"-c", codexOverride("model_provider", providerID),
			"-c", codexOverride(prefix+".name", "Codex Remote API"),
			"-c", codexOverride(prefix+".base_url", profile.BaseURL),
			"-c", codexOverride(prefix+".wire_api", "responses"),
			"-c", codexOverride(prefix+".env_key", CodexProfileAPIKeyEnv),
			"-c", prefix + ".requires_openai_auth=false",
			"-c", prefix + ".supports_websockets=false",
			"-c", codexOverride("cli_auth_credentials_store", "ephemeral"),
		},
		ClearedEnvKeys: nonNativeClearedEnvKeys(r.NativeProviderEnvKeys),
		SecretChildEnv: []string{CodexProfileAPIKeyEnv + "=" + profile.APIKey},
	}
	subagentModel := strings.TrimSpace(profile.SubagentModel)
	if subagentModel != "" {
		launch.CLIOverrides = append(launch.CLIOverrides, "-c", codexOverride("agents.default_subagent_model", subagentModel))
	}
	reviewModel := strings.TrimSpace(profile.ReviewModel)
	if reviewModel == "" {
		reviewModel = strings.TrimSpace(profile.Model)
	}
	if reviewModel != "" {
		launch.CLIOverrides = append(launch.CLIOverrides, "-c", codexOverride("review_model", reviewModel))
	}
	catalog, known := codexcatalog.IdentifyEmbeddedCatalog(profile.BaseURL, profile.Model)
	if known {
		var catalogPath string
		var catalogJSON []byte
		needsPatchedCatalog := subagentModel != "" ||
			profile.ContextWindow > 0 ||
			!codexcatalog.HasEmbeddedSlug(catalog, profile.Model) ||
			profile.VisionSupported
		switch {
		case known && !needsPatchedCatalog:
			catalogPath = catalog.CatalogPath(r.ManagedModelCatalogDir)
			catalogJSON = catalog.CatalogJSON()
		default:
			catalogPath = catalog.CatalogPath(r.ManagedModelCatalogDir)
			visionSupported := profile.VisionSupported
			catalogJSON = codexcatalog.BuildEmbeddedModelCatalogWithOverrides(
				catalog,
				[]string{profile.Model, profile.ReviewModel, profile.SubagentModel},
				codexcatalog.ModelCatalogOverrides{
					ContextWindow:   profile.ContextWindow,
					VisionSupported: &visionSupported,
					ReasoningEffort: profile.ReasoningEffort,
				},
			)
		}
		if catalogPath == "" || len(catalogJSON) == 0 {
			return RuntimeProjection{}, runtimeError(ErrorManagedModelCatalogMissing)
		}
		launch.CLIOverrides = append(launch.CLIOverrides, "-c", codexOverride("model_catalog_json", catalogPath))
		launch.ManagedFiles = append(launch.ManagedFiles, LaunchManagedFile{
			Path:    catalogPath,
			Content: catalogJSON,
		})
	}
	// 临时兼容 MiMo 当前网关能力：关闭 Codex 的 web search runtime override。
	// 等 MiMo 网关支持 web search 后删除这段定向 hack。
	if known && catalog.Kind == codexcatalog.MimoCatalog.Kind {
		launch.CLIOverrides = append(launch.CLIOverrides, "-c", codexOverride("web_search", "disabled"))
	}
	return RuntimeProjection{Connection: connection, Thread: thread, Launch: launch}, nil
}

func (r RuntimeResolver) validateOAuthState() (*state.CodexOAuthProfileState, error) {
	oauth := r.OAuthState
	if oauth == nil || oauth.ProfileID != state.OAuthCodexProfileID {
		return nil, runtimeError(ErrorProfileRevisionUnavailable)
	}
	switch oauth.Status {
	case string(OAuthProbeStatusDetected):
	case string(OAuthProbeStatusMissing):
		return nil, runtimeError(ErrorOAuthMissing)
	default:
		if code := knownOAuthProbeRuntimeError(oauth.LastProbeErrorCode); code != "" {
			return nil, runtimeError(code)
		}
		return nil, runtimeError(ErrorOAuthProbeUnknown)
	}
	if oauth.AvailabilityCode != "" {
		return nil, runtimeError(oauth.AvailabilityCode)
	}
	return oauth, nil
}

func (r RuntimeResolver) resolveOAuth(ref state.CodexAdmissionRef, capabilitySet string) (RuntimeProjection, error) {
	oauth, err := r.validateOAuthState()
	if err != nil {
		return RuntimeProjection{}, err
	}
	if oauth.Revision != ref.ProfileRef.Revision {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}
	if capabilitySet != CodexProfileCapabilitySetV1 {
		code := strings.TrimSpace(r.CapabilityErrorCode)
		if code == "" {
			code = ErrorCodexCapabilityUnsupported
		}
		return RuntimeProjection{}, runtimeErrorWithStage(code, r.CapabilityErrorStage)
	}
	if strings.TrimSpace(oauth.CapabilitySet) != CodexProfileCapabilitySetV1 {
		return RuntimeProjection{}, runtimeError(ErrorCodexCapabilityUnsupported)
	}
	preference, ok := r.resolvePreference(ref.ContextPreferenceRef)
	if !ok {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}
	connection := state.CodexConnectionContract{
		ProfileRef:           ref.ProfileRef,
		ConnectionGeneration: oauth.AuthGeneration,
		Kind:                 state.CodexProfileKindOAuth,
		ModelProviderID:      "openai",
		ModelEndpointID:      "openai_chatgpt_official",
		ChatGPTEndpointID:    "chatgpt_official",
		CapabilitySet:        capabilitySet,
	}
	connection.ConnectionContractID = connectionContractID(connection)
	thread := defaultThreadPolicy(preference)
	thread.ThreadPolicyID = threadPolicyID(ref, thread)
	return RuntimeProjection{
		Connection: connection,
		Thread:     thread,
		Launch: SecretLaunchMaterial{
			CLIOverrides: []string{
				"-c", codexOverride("model_provider", "openai"),
				"-c", codexOverride("openai_base_url", ""),
			},
			ClearedEnvKeys: nonNativeClearedEnvKeys(r.NativeProviderEnvKeys),
		},
	}, nil
}

func (r RuntimeResolver) resolveDerivedOAuth(ref state.CodexAdmissionRef, profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference, capabilitySet string) (RuntimeProjection, error) {
	oauth, err := r.validateOAuthState()
	if err != nil {
		return RuntimeProjection{}, err
	}
	if strings.TrimSpace(oauth.CapabilitySet) != CodexProfileCapabilitySetV1 {
		return RuntimeProjection{}, runtimeError(ErrorCodexCapabilityUnsupported)
	}
	connection := state.CodexConnectionContract{
		ProfileRef:           ref.ProfileRef,
		ConnectionGeneration: oauth.AuthGeneration,
		Kind:                 state.CodexProfileKindOAuth,
		ModelProviderID:      "openai",
		ModelEndpointID:      "openai_chatgpt_official",
		ChatGPTEndpointID:    "chatgpt_official",
		CapabilitySet:        capabilitySet,
	}
	connection.ConnectionContractID = connectionContractID(connection)
	thread := explicitDerivedThreadPolicy(profile, preference)
	thread.ThreadPolicyID = threadPolicyID(ref, thread)
	cliOverrides := []string{
		"-c", codexOverride("model_provider", "openai"),
		"-c", codexOverride("openai_base_url", ""),
	}
	cliOverrides = appendDerivedModelCLIOverrides(cliOverrides, profile)
	return RuntimeProjection{
		Connection: connection,
		Thread:     thread,
		Launch: SecretLaunchMaterial{
			CLIOverrides:   cliOverrides,
			ClearedEnvKeys: nonNativeClearedEnvKeys(r.NativeProviderEnvKeys),
		},
	}, nil
}

func (r RuntimeResolver) resolveDerivedNative(ref state.CodexAdmissionRef, profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference, capabilitySet string) (RuntimeProjection, error) {
	if r.Native.ConnectionGeneration == 0 {
		return RuntimeProjection{}, runtimeError(ErrorProfileRevisionUnavailable)
	}
	connection := state.CodexConnectionContract{
		ProfileRef:           ref.ProfileRef,
		ConnectionGeneration: r.Native.ConnectionGeneration,
		Kind:                 state.CodexProfileKindNative,
		ModelProviderID:      strings.TrimSpace(r.Native.ModelProviderID),
		ModelEndpointID:      strings.TrimSpace(r.Native.ModelEndpointID),
		ChatGPTEndpointID:    strings.TrimSpace(r.Native.ChatGPTEndpointID),
		CapabilitySet:        capabilitySet,
	}
	connection.ConnectionContractID = connectionContractID(connection)
	thread := explicitDerivedThreadPolicy(profile, preference)
	thread.ThreadPolicyID = threadPolicyID(ref, thread)
	cliOverrides := appendDerivedModelCLIOverrides(nil, profile)
	return RuntimeProjection{
		Connection: connection,
		Thread:     thread,
		Launch: SecretLaunchMaterial{
			CLIOverrides: cliOverrides,
		},
	}, nil
}

func appendDerivedModelCLIOverrides(cliOverrides []string, profile config.CodexAPIProfileSecretConfig) []string {
	if subagentModel := strings.TrimSpace(profile.SubagentModel); subagentModel != "" {
		cliOverrides = append(cliOverrides, "-c", codexOverride("agents.default_subagent_model", subagentModel))
	}
	if reviewModel := strings.TrimSpace(profile.ReviewModel); reviewModel != "" {
		cliOverrides = append(cliOverrides, "-c", codexOverride("review_model", reviewModel))
	}
	return cliOverrides
}

func (r RuntimeResolver) resolveNative(ref state.CodexAdmissionRef, preference state.ProfileContextPreference, capabilitySet string) (RuntimeProjection, bool) {
	if r.Native.Revision != ref.ProfileRef.Revision || r.Native.ConnectionGeneration == 0 {
		return RuntimeProjection{}, false
	}
	connection := state.CodexConnectionContract{
		ProfileRef:           ref.ProfileRef,
		ConnectionGeneration: r.Native.ConnectionGeneration,
		Kind:                 state.CodexProfileKindNative,
		ModelProviderID:      strings.TrimSpace(r.Native.ModelProviderID),
		ModelEndpointID:      strings.TrimSpace(r.Native.ModelEndpointID),
		ChatGPTEndpointID:    strings.TrimSpace(r.Native.ChatGPTEndpointID),
		CapabilitySet:        capabilitySet,
	}
	connection.ConnectionContractID = connectionContractID(connection)
	thread := defaultThreadPolicy(preference)
	thread.ThreadPolicyID = threadPolicyID(ref, thread)
	return RuntimeProjection{Connection: connection, Thread: thread}, true
}

func findAPIProfileRevision(records []config.CodexAPIProfileRecord, ref state.CodexProfileRef) (config.CodexAPIProfileSecretConfig, bool) {
	for _, record := range records {
		if record.ID != ref.ID {
			continue
		}
		for _, revision := range record.Revisions {
			if revision.ID == ref.ID && revision.Revision == ref.Revision {
				return revision, true
			}
		}
	}
	return config.CodexAPIProfileSecretConfig{}, false
}

func explicitDerivedThreadPolicy(profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference) state.CodexThreadPolicy {
	modelMode := state.CodexThreadValueDefault
	model := strings.TrimSpace(profile.Model)
	if model != "" {
		modelMode = state.CodexThreadValueExplicit
	}
	reviewMode := state.CodexReviewModelConfig
	if strings.TrimSpace(profile.ReviewModel) != "" {
		reviewMode = state.CodexReviewModelExplicit
	} else if model != "" {
		reviewMode = state.CodexReviewModelSameAsMain
	}
	reasoningMode := state.CodexThreadValueDefault
	reasoningEffort := strings.TrimSpace(profile.ReasoningEffort)
	if reasoningEffort != "" {
		reasoningMode = state.CodexThreadValueExplicit
	}
	policy := state.CodexThreadPolicy{
		ModelMode:            modelMode,
		Model:                model,
		ReviewModelMode:      reviewMode,
		ReviewModel:          strings.TrimSpace(profile.ReviewModel),
		ReasoningMode:        reasoningMode,
		ReasoningEffort:      reasoningEffort,
		DeveloperInstruction: "",
		ContextMode:          preference.Mode,
		PreferenceRevision:   preference.Revision,
	}
	applyContextPreference(&policy)
	if profile.ContextWindow > 0 {
		policy.ContextWindow = int64(profile.ContextWindow)
		policy.AutoCompactLimit = int64(profile.ContextWindow) * 90 / 100
	}
	return policy
}

func explicitAPIThreadPolicy(profile config.CodexAPIProfileSecretConfig, preference state.ProfileContextPreference) state.CodexThreadPolicy {
	reviewMode := state.CodexReviewModelSameAsMain
	if strings.TrimSpace(profile.ReviewModel) != "" {
		reviewMode = state.CodexReviewModelExplicit
	}
	reasoningMode := state.CodexThreadValueDefault
	reasoningEffort := ""
	if strings.TrimSpace(profile.ReasoningEffort) != "" {
		reasoningMode = state.CodexThreadValueExplicit
		reasoningEffort = strings.TrimSpace(profile.ReasoningEffort)
	}
	policy := state.CodexThreadPolicy{
		ModelMode:            state.CodexThreadValueExplicit,
		Model:                profile.Model,
		ReviewModelMode:      reviewMode,
		ReviewModel:          profile.ReviewModel,
		ReasoningMode:        reasoningMode,
		ReasoningEffort:      reasoningEffort,
		DeveloperInstruction: "",
		ContextMode:          preference.Mode,
		PreferenceRevision:   preference.Revision,
	}
	applyContextPreference(&policy)
	if profile.ContextWindow > 0 {
		policy.ContextWindow = int64(profile.ContextWindow)
		policy.AutoCompactLimit = int64(profile.ContextWindow) * 90 / 100
	}
	return policy
}

func defaultThreadPolicy(preference state.ProfileContextPreference) state.CodexThreadPolicy {
	policy := state.CodexThreadPolicy{
		ModelMode:          state.CodexThreadValueDefault,
		ReviewModelMode:    state.CodexReviewModelConfig,
		ReasoningMode:      state.CodexThreadValueDefault,
		ContextMode:        preference.Mode,
		PreferenceRevision: preference.Revision,
	}
	applyContextPreference(&policy)
	return policy
}

func applyContextPreference(policy *state.CodexThreadPolicy) {
	switch policy.ContextMode {
	case state.CodexContextModePrice272K:
		policy.ContextWindow = 272000
		policy.AutoCompactLimit = 244800
	case state.CodexContextModeExtended:
		policy.ContextWindow = 1000000
		policy.AutoCompactLimit = 900000
	default:
		policy.ContextMode = state.CodexContextModeDefault
	}
}

func internalProviderID(profileID string) string {
	return internalProviderIDWithSeed(profileID, 0)
}

func availableInternalProviderID(profileID string, reserved []string) string {
	for seed := uint64(0); ; seed++ {
		candidate := internalProviderIDWithSeed(profileID, seed)
		if !containsFold(reserved, candidate) {
			return candidate
		}
	}
}

func internalProviderIDWithSeed(profileID string, seed uint64) string {
	input := "codex-remote-profile-provider-v1\x00" + profileID
	if seed > 0 {
		input += "\x00collision:" + strconv.FormatUint(seed, 10)
	}
	sum := sha256.Sum256([]byte(input))
	return "codex_remote_profile_" + hex.EncodeToString(sum[:12])
}

func connectionContractID(contract state.CodexConnectionContract) string {
	identity := []string{
		"codex-connection-v1",
		contract.ProfileRef.ID,
		strconv.FormatUint(contract.ConnectionGeneration, 10),
		string(contract.Kind),
		contract.ModelProviderID,
		contract.ModelEndpointID,
		contract.ChatGPTEndpointID,
		contract.CapabilitySet,
	}
	return hashContract(identity)
}

func threadPolicyID(ref state.CodexAdmissionRef, policy state.CodexThreadPolicy) string {
	policy.ThreadPolicyID = ""
	raw, _ := json.Marshal(struct {
		Ref    state.CodexAdmissionRef `json:"ref"`
		Policy state.CodexThreadPolicy `json:"policy"`
	}{Ref: ref, Policy: policy})
	return hashContract([]string{"codex-thread-policy-v1", string(raw)})
}

func hashContract(parts []string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "v1:" + hex.EncodeToString(sum[:])
}

func codexOverride(key, value string) string {
	return strings.TrimSpace(key) + "=" + strconv.Quote(strings.TrimSpace(value))
}

func runtimeError(code string) error {
	return &RuntimeError{Code: code}
}

func runtimeErrorWithStage(code, stage string) error {
	return &RuntimeError{Code: code, Stage: strings.TrimSpace(stage)}
}

func knownOAuthProbeRuntimeError(code string) string {
	switch strings.TrimSpace(code) {
	case ErrorCodexCapabilityUnsupported:
		return ErrorCodexCapabilityUnsupported
	case ErrorOAuthProbeUnknown:
		return ErrorOAuthProbeUnknown
	default:
		return ""
	}
}

func nonNativeClearedEnvKeys(nativeProviderEnvKeys []string) []string {
	keys := ConflictingCodexAuthEnvKeys()
	for _, key := range nativeProviderEnvKeys {
		key = strings.TrimSpace(key)
		if key == "" || containsFold(keys, key) {
			continue
		}
		keys = append(keys, key)
	}
	return keys
}
