package claudeheadless

import (
	"encoding/json"
	"strings"
	"testing"

	"openuai/internal/llm"
)

// Registering from init() is what makes the provider selectable without
// anyone knowing an executable exists, so the registered descriptor is what
// has to be pinned, including the authentication metadata used by settings.
func TestRegisteredDescriptorCarriesTheChosenName(t *testing.T) {
	d, ok := llm.Lookup(name)
	if !ok {
		t.Fatalf("provider %q is not registered, so it cannot appear in the provider list", name)
	}
	if d.Name != "claude-headless" {
		t.Errorf("Name = %q, want claude-headless: a configuration that selected the plugin persists this", d.Name)
	}
	if d.DisplayName != "Claude Code" {
		t.Errorf("DisplayName = %q, want Claude Code", d.DisplayName)
	}
	if d.SecretPlaceholder != "" {
		t.Errorf("SecretPlaceholder = %q, want no API key prompt", d.SecretPlaceholder)
	}
	if d.Credential != llm.CredentialNone {
		t.Errorf("Credential = %q, want %q for externally managed authentication", d.Credential, llm.CredentialNone)
	}
	if d.DefaultModel != "opus" {
		t.Errorf("DefaultModel = %q, want opus", d.DefaultModel)
	}
	if d.New == nil {
		t.Error("the descriptor has no constructor, so the core cannot build it")
	}
}

// --tools "" is what makes this a model backend rather than a second agent,
// and --setting-sources user is what stops the run reading the working
// directory's settings. Both are load-bearing, so their absence is a test
// failure.
func TestArgsLeaveTheAgentNoToolsAndNoHostSettings(t *testing.T) {
	args := invocation{model: "opus", system: "sys", prompt: "hi"}.args()
	joined := strings.Join(args, " ")

	for _, want := range []string{"-p", "--output-format stream-json", "--verbose", "--setting-sources user", "--strict-mcp-config"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args are missing %q: %v", want, args)
		}
	}
	// --tools is followed by an empty string, which does not survive a naive
	// join, so it is checked positionally.
	found := false
	for i, a := range args {
		if a == "--tools" && i+1 < len(args) && args[i+1] == "" {
			found = true
		}
	}
	if !found {
		t.Errorf(`args do not pass --tools "": %q`, args)
	}
}

// The prompt carries the whole conversation and Linux caps a single argument
// at 128 KiB, so it must stay out of argv entirely; -p with no value is what
// makes the child read it from stdin instead.
func TestPromptIsNotAnArgument(t *testing.T) {
	args := invocation{model: "opus", system: "sys", prompt: "the whole conversation"}.args()
	for _, a := range args {
		if a == "the whole conversation" {
			t.Fatalf("the prompt is passed as an argument, where 128 KiB is the ceiling: %q", args)
		}
	}
	// -p has to be there, and has to be followed by a flag rather than a value,
	// or the child reads its prompt from the wrong place.
	for i, a := range args {
		if a != "-p" {
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			t.Errorf("-p is followed by %q, so stdin would not be read: %q", args[i+1], args)
		}
		return
	}
	t.Errorf("args do not pass -p: %q", args)
}

// --bare never reads OAuth credentials or the keychain, so on the prior-login
// path — the ordinary one — it would authenticate nothing. It belongs only to
// the API key path.
func TestBareIsUsedOnlyWithAnAPIKey(t *testing.T) {
	withKey := strings.Join(invocation{apiKey: "sk-ant-x"}.args(), " ")
	if !strings.Contains(withKey, "--bare") {
		t.Error("an API key run does not pass --bare, so it would read host configuration it does not need")
	}

	withSession := strings.Join(invocation{}.args(), " ")
	if strings.Contains(withSession, "--bare") {
		t.Error("a prior-login run passes --bare, which never reads OAuth credentials: it would authenticate nothing")
	}
}

// A bad credential is retried ten times over about three minutes, while the
// core abandons a call long before that. Reporting the category on the first
// retry is what turns that into a message someone can act on.
func TestFatalRetryIsSurfacedImmediately(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","model":"claude-opus-5","tools":[]}`,
		`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":401,"error":"authentication_failed"}`,
		`{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"error_status":401,"error":"authentication_failed"}`,
	}, "\n")

	_, err := parseStream(strings.NewReader(stream))
	if err == nil {
		t.Fatal("parseStream() = nil error on an authentication failure, want it reported")
	}
	if !strings.Contains(err.Error(), "auth login") {
		t.Errorf("error = %q, want it to name the action that fixes it", err)
	}
}

// A category that retrying can fix must not abort the run: that is what the
// retry is for.
func TestRetryableCategoryIsLeftToTheRetry(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":529,"error":"overloaded"}`,
		`{"type":"result","result":"done","usage":{"input_tokens":5,"output_tokens":7},"total_cost_usd":0.01}`,
	}, "\n")

	out, err := parseStream(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("parseStream() = %v, want the overload left to the retry", err)
	}
	if out.Text != "done" {
		t.Errorf("text = %q, want done", out.Text)
	}
}

// The resolved model id comes back on every run, so usage is costed against a
// real name rather than the alias that was asked for.
func TestResolvedModelIsReportedNotTheAlias(t *testing.T) {
	stream := `{"type":"system","subtype":"init","model":"claude-opus-5","tools":[]}` + "\n" +
		`{"type":"result","result":"hi","usage":{"input_tokens":11,"output_tokens":3}}`

	out, err := parseStream(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("parseStream() = %v", err)
	}
	resp := out.response("opus")
	if resp.Model != "claude-opus-5" {
		t.Errorf("Model = %q, want the resolved id claude-opus-5", resp.Model)
	}
	if resp.InputTokens != 11 || resp.OutputTokens != 3 {
		t.Errorf("tokens = %d/%d, want 11/3", resp.InputTokens, resp.OutputTokens)
	}

	// With no init event there is nothing to resolve, so the alias stands.
	bare, _ := parseStream(strings.NewReader(`{"type":"result","result":"hi"}`))
	if got := bare.response("sonnet").Model; got != "sonnet" {
		t.Errorf("Model = %q with no init event, want the alias sonnet", got)
	}
}

// An unknown event type must not break the parse: the stream gains event
// types, and a provider that fails on one it has never seen is a provider that
// breaks on an upgrade.
func TestUnknownEventsAreIgnored(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"something_new","whatever":{"nested":true}}`,
		`not json at all`,
		`{"type":"result","result":"still fine","usage":{"output_tokens":2}}`,
	}, "\n")

	out, err := parseStream(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("parseStream() = %v, want unknown events ignored", err)
	}
	if out.Text != "still fine" {
		t.Errorf("text = %q", out.Text)
	}
}

// A run that reports failure in its result line has to fail the call, or a
// turn silently succeeds with no content.
func TestResultMarkedAsErrorFailsTheCall(t *testing.T) {
	_, err := parseStream(strings.NewReader(
		`{"type":"result","is_error":true,"result":"something went wrong","terminal_reason":"api_error"}`))
	if err == nil || !strings.Contains(err.Error(), "something went wrong") {
		t.Errorf("error = %v, want the reported failure", err)
	}
}

// Tool calls come back as data because the tools belong to openuai, so the
// mapping onto llm.ToolCall is the whole point of the structured answer.
func TestStructuredAnswerBecomesToolCalls(t *testing.T) {
	out := &outcome{StructuredOutput: json.RawMessage(
		`{"reply":"","tool_calls":[{"name":"read_file","arguments":{"path":"/tmp/x"}},{"name":"bash","arguments":{"command":"ls"}}]}`)}

	a, err := parseAnswer(out)
	if err != nil {
		t.Fatalf("parseAnswer() = %v", err)
	}
	calls := a.toolCalls()
	if len(calls) != 2 {
		t.Fatalf("got %d tool calls, want 2", len(calls))
	}
	if calls[0].Name != "read_file" || calls[0].Arguments["path"] != "/tmp/x" {
		t.Errorf("first call = %+v", calls[0])
	}
	// The core matches a result back to its call by id, and the headless run
	// mints none, so each call needs a distinct one.
	if calls[0].ID == "" || calls[0].ID == calls[1].ID {
		t.Errorf("ids are not distinct: %q and %q", calls[0].ID, calls[1].ID)
	}
}

// A text answer with no structured output is the ordinary case when nothing is
// called, and it must not be read as an empty reply.
func TestPlainTextAnswerSurvivesWithNoStructuredOutput(t *testing.T) {
	a, err := parseAnswer(&outcome{Text: "just an answer"})
	if err != nil {
		t.Fatalf("parseAnswer() = %v", err)
	}
	if a.Reply != "just an answer" {
		t.Errorf("Reply = %q", a.Reply)
	}
	if len(a.toolCalls()) != 0 {
		t.Errorf("tool calls = %v, want none", a.toolCalls())
	}
}

// The prompt is the only channel to the model, so a tool result has to arrive
// tied to the call it answers or the loop cannot proceed.
func TestPromptTiesToolResultsToTheirCalls(t *testing.T) {
	prompt := renderPrompt([]llm.Message{
		{Role: llm.RoleUser, Content: "list the files"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "bash", Arguments: map[string]string{"command": "ls"}}}},
		{Role: llm.RoleToolResult, ToolCallID: "call_1", Content: "a.txt"},
	}, []llm.ToolDefinition{{
		Name:        "bash",
		Description: "run a command",
		Parameters:  []llm.ToolParam{{Name: "command", Type: "string", Description: "the command", Required: true}},
	}})

	for _, want := range []string{"bash: run a command", "command (string, required)", "call_1", "a.txt"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt does not carry %q:\n%s", want, prompt)
		}
	}
}

// Images now travel with the run as image blocks; the prompt points at them
// so the model knows which message each one belongs to.
func TestImagesAreDeclaredInThePrompt(t *testing.T) {
	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: "what is on screen?", Images: []string{"iVBOR", "iVBOR"}},
	}
	prompt := renderPrompt(msgs, nil)
	if !strings.Contains(prompt, "image #1") || !strings.Contains(prompt, "image #2") || len(runImages(msgs)) != 2 {
		t.Errorf("prompt does not declare the attached images:\n%s", prompt)
	}
}

// The result line carries a whole reply, which outgrows a scanner's default
// buffer. A long answer must not come back as a read error.
func TestLongResultLineIsRead(t *testing.T) {
	long := strings.Repeat("x", 200*1024)
	line, err := json.Marshal(map[string]any{"type": "result", "result": long})
	if err != nil {
		t.Fatal(err)
	}
	out, err := parseStream(strings.NewReader(string(line)))
	if err != nil {
		t.Fatalf("parseStream() on a %d byte result = %v", len(long), err)
	}
	if len(out.Text) != len(long) {
		t.Errorf("text is %d bytes, want %d", len(out.Text), len(long))
	}
}

// The provider is reached through the same interfaces as any other, and the
// core probes the optional ones by type assertion — so what the core will
// actually find is asserted here rather than assumed.
func TestProviderSatisfiesTheInterfacesTheCoreProbes(t *testing.T) {
	d, ok := llm.Lookup(name)
	if !ok {
		t.Fatalf("provider %q is not registered", name)
	}
	built := d.New(stubStore{})

	if _, ok := built.(llm.ToolCallProvider); !ok {
		t.Error("the built provider is not a ToolCallProvider, so a turn would run without tools")
	}
	if _, ok := built.(interface{ Ready() bool }); !ok {
		t.Error("the built provider reports no readiness, so the settings screen cannot tell it is unusable")
	}
	if _, ok := built.(interface{ SetSecret(string) error }); !ok {
		t.Error("the built provider takes no secret, so the optional API key path is unreachable")
	}
	if got := built.Name(); got != name {
		t.Errorf("Name() = %q, want %q", got, name)
	}
	if len(built.Models()) == 0 {
		t.Error("the provider offers no models")
	}
}

// stubStore stands in for the per-provider settings slot the core hands every
// provider. Credentials living there rather than in a file of the provider's
// own is one of the things moving in-tree bought.
type stubStore struct{ value string }

func (s stubStore) Get(string) string     { return s.value }
func (s stubStore) Set(_, _ string) error { return nil }

// The optional API key now lives in the store the core supplies, so a key
// already saved there has to reach the provider that is built from it.
func TestTheOptionalKeyComesFromTheCoreStore(t *testing.T) {
	p := New(stubStore{value: "sk-ant-from-store"})
	if got := p.key(); got != "sk-ant-from-store" {
		t.Errorf("key() = %q, want the value the core store held", got)
	}
}

// The core ships no prices of its own, so a provider that declares none has
// every turn costed at zero — silently, because a missing price raises
// nothing. init() declares them into the core's table, so that is where they
// are checked: every model offered, and the id each alias resolves to, since
// it is the resolved id a run reports and therefore the one that gets priced.
func TestEveryOfferedModelIsPriced(t *testing.T) {
	d, ok := llm.Lookup(name)
	if !ok {
		t.Fatalf("provider %q is not registered", name)
	}
	// The offered list lives on the provider, not the descriptor.
	for _, m := range append(append([]string{}, models...), d.DefaultModel) {
		price, ok := llm.ModelPricing(m)
		if !ok {
			t.Errorf("model %q is offered but has no price, so its turns cost zero", m)
			continue
		}
		if price[0] <= 0 || price[1] <= 0 {
			t.Errorf("model %q is priced %v, want both figures above zero", m, price)
		}
	}
	// The alias is what is asked for; the resolved id is what comes back and
	// what the core looks up.
	for _, resolved := range []string{"claude-opus-5", "claude-sonnet-5", "claude-haiku-4-5"} {
		if _, ok := llm.ModelPricing(resolved); !ok {
			t.Errorf("resolved id %q has no price, so a run reporting it costs zero", resolved)
		}
	}
}
