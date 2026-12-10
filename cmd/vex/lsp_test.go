package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"vex/compiler/source"
)

func TestLSPTranscriptPublishesVersionedDiagnosticsAndFormats(t *testing.T) {
	uri := "file:///C:/work/main.vx"
	invalid := "module app\nfn main() { let face = \"😀\"; let value: i32 = ; }\n"
	valid := "module app\nfn main(){let face=\"😀\";return;}\n"
	var input bytes.Buffer
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"languageId":"vex","version":4,"text":%q}}}`, uri, invalid),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":3},"contentChanges":[{"text":"stale"}]}}`, uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":5},"contentChanges":[{"text":%q}]}}`, uri, valid),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/semanticTokens/full","params":{"textDocument":{"uri":%q}}}`, uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"textDocument/formatting","params":{"textDocument":{"uri":%q},"options":{"tabSize":4,"insertSpaces":true}}}`, uri),
		`{"jsonrpc":"2.0","id":4,"method":"shutdown","params":null}`,
		`{"jsonrpc":"2.0","method":"exit","params":null}`,
	} {
		writeTestLSPMessage(&input, message)
	}
	var output bytes.Buffer
	if err := runLanguageServer(&input, &output); err != nil {
		t.Fatalf("language server transcript: %v", err)
	}

	reader := bufio.NewReader(&output)
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if len(messages) != 6 {
		t.Fatalf("got %d protocol messages, want initialize, open diagnostics, change diagnostics, semantic tokens, formatting and shutdown: %#v", len(messages), messages)
	}
	initialize := messages[0]["result"].(map[string]any)["capabilities"].(map[string]any)
	if initialize["documentFormattingProvider"] != true || initialize["referencesProvider"] == nil || initialize["definitionProvider"] != true || initialize["renameProvider"] != true || initialize["textDocumentSync"].(map[string]any)["change"] != float64(2) || initialize["semanticTokensProvider"].(map[string]any)["full"] != true {
		t.Fatalf("initialize capabilities missing sync/format support: %#v", initialize)
	}
	openParams := messages[1]["params"].(map[string]any)
	if openParams["version"] != float64(4) {
		t.Fatalf("open diagnostics version = %#v, want 4", openParams["version"])
	}
	diagnostics := openParams["diagnostics"].([]any)
	if len(diagnostics) == 0 {
		t.Fatalf("didOpen should publish the syntax diagnostic: %#v", openParams)
	}
	first := diagnostics[0].(map[string]any)
	if first["severity"] != float64(1) || first["source"] != "vex" {
		t.Fatalf("diagnostic metadata missing: %#v", first)
	}
	start := first["range"].(map[string]any)["start"].(map[string]any)
	if start["line"] != float64(1) || start["character"] != float64(46) {
		t.Fatalf("diagnostic UTF-16 position = %#v, want line 1 character 46", start)
	}
	changeParams := messages[2]["params"].(map[string]any)
	if changeParams["version"] != float64(5) || len(changeParams["diagnostics"].([]any)) != 0 {
		t.Fatalf("valid version 5 edit should replace diagnostics after ignoring stale version 3: %#v", changeParams)
	}
	semanticResult := lspResponseByID(t, messages, 2)["result"].(map[string]any)
	if len(semanticResult["data"].([]any)) == 0 {
		t.Fatalf("semantic-token request returned no data: %#v", semanticResult)
	}
	edits := lspResponseByID(t, messages, 3)["result"].([]any)
	if len(edits) != 1 || !strings.Contains(edits[0].(map[string]any)["newText"].(string), "fn main() {") {
		t.Fatalf("formatting result = %#v", edits)
	}
	shutdown := lspResponseByID(t, messages, 4)
	if shutdown["result"] != nil {
		t.Fatalf("shutdown response = %#v", shutdown)
	}
}

func TestLSPCancelRequestReturnsRequestCancelled(t *testing.T) {
	uri := "file:///C:/work/cancel.vx"
	var first, remaining bytes.Buffer
	writeTestLSPMessage(&first, fmt.Sprintf(`{"jsonrpc":"2.0","id":21,"method":"textDocument/definition","params":{"textDocument":{"uri":%q},"position":{"line":0,"character":0}}}`, uri))
	for _, message := range []string{
		`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":21}}`,
		`{"jsonrpc":"2.0","id":22,"method":"shutdown","params":null}`,
		`{"jsonrpc":"2.0","method":"exit","params":null}`,
	} {
		writeTestLSPMessage(&remaining, message)
	}
	requestStarted := make(chan struct{})
	server := &languageServer{
		in:  bufio.NewReader(io.MultiReader(bytes.NewReader(first.Bytes()), requestGateReader{started: requestStarted, reader: bytes.NewReader(remaining.Bytes())})),
		out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: {uri: uri, version: 1, text: []byte("module app\nfn main() {}\n")}},
		writeMu: &sync.Mutex{}, requestMu: &sync.Mutex{}, requestCancels: make(map[string]context.CancelFunc),
		requestWG: &sync.WaitGroup{}, requestSlots: make(chan struct{}, maxLSPConcurrentRequests), asyncErrMu: &sync.Mutex{},
		requestGate: func(ctx context.Context) { close(requestStarted); <-ctx.Done() },
	}
	if err := runLanguageServerLoop(server); err != nil {
		t.Fatalf("language server loop: %v", err)
	}
	messages := readLSPNotifications(t, bufio.NewReader(server.out.(*bytes.Buffer)))
	if len(messages) != 2 {
		t.Fatalf("response count = %d, want canceled request and shutdown: %#v", len(messages), messages)
	}
	cancelled := lspResponseByID(t, messages, 21)
	if cancelled["error"].(map[string]any)["code"] != float64(-32800) {
		t.Fatalf("canceled request response = %#v, want RequestCancelled (-32800)", cancelled)
	}
	shutdown := lspResponseByID(t, messages, 22)
	if shutdown["result"] != nil {
		t.Fatalf("shutdown response = %#v, want null result", shutdown)
	}
}

type requestGateReader struct {
	started <-chan struct{}
	reader  *bytes.Reader
}

func (r requestGateReader) Read(p []byte) (int, error) {
	<-r.started
	return r.reader.Read(p)
}

func lspResponseByID(t *testing.T, messages []map[string]any, id int) map[string]any {
	t.Helper()
	for _, message := range messages {
		if message["id"] == float64(id) {
			return message
		}
	}
	t.Fatalf("JSON-RPC response with id %d not found: %#v", id, messages)
	return nil
}

func TestLSPIncrementalChangesUseUTF16Coordinates(t *testing.T) {
	file := sourceForLSP("a😀b\r\nnext")
	if got := byteOffsetAtUTF16(file, lspPosition{Line: 0, Character: 3}); got != len("a😀") {
		t.Fatalf("UTF-16 column 3 offset = %d, want %d", got, len("a😀"))
	}
	if got := byteOffsetAtUTF16(file, lspPosition{Line: 1, Character: 4}); got != len("a😀b\r\nnext") {
		t.Fatalf("end position offset = %d, want %d", got, len("a😀b\r\nnext"))
	}
	doc := &lspDocument{uri: "file:///memory.vx", text: []byte("a😀b"), version: 1}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{doc.uri: doc}}
	params := json.RawMessage(`{"textDocument":{"uri":"file:///memory.vx","version":2},"contentChanges":[{"range":{"start":{"line":0,"character":3},"end":{"line":0,"character":4}},"text":"c"}]}`)
	if problem := server.didChange(params); problem != nil {
		t.Fatalf("incremental change failed: %+v", problem)
	}
	if got := string(doc.text); got != "a😀c" || doc.version != 2 {
		t.Fatalf("incremental edit yielded %q version %d, want a😀c version 2", got, doc.version)
	}
	invalid := json.RawMessage(`{"textDocument":{"uri":"file:///memory.vx","version":3},"contentChanges":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}},"text":"discarded"},{"range":{"start":{"line":0,"character":3},"end":{"line":0,"character":1}},"text":"bad"}]}`)
	if problem := server.didChange(invalid); problem == nil {
		t.Fatal("reversed incremental range should be rejected")
	}
	if got := string(doc.text); got != "a😀c" || doc.version != 2 {
		t.Fatalf("rejected changes partially mutated document to %q version %d", got, doc.version)
	}
}

func TestLSPOpenDocumentBudgetRejectsOpenAndChangeTransactionally(t *testing.T) {
	firstURI := "file:///C:/work/first.vx"
	secondURI := "file:///C:/work/second.vx"
	var input bytes.Buffer
	for _, message := range []string{
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":1,"text":"123456"}}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":1,"text":"12345"}}}`, secondURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":2},"contentChanges":[{"text":"12345678901"}]}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q,"version":3},"contentChanges":[{"text":"1234"}]}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, firstURI),
	} {
		writeTestLSPMessage(&input, message)
	}
	var output bytes.Buffer
	if err := runLanguageServerWithOpenDocumentLimit(&input, &output, 10); err != nil {
		t.Fatalf("language server transcript: %v", err)
	}
	reader := bufio.NewReader(&output)
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if len(messages) != 5 {
		t.Fatalf("got %d diagnostics notifications, want one per open, rejected change, accepted change and close", len(messages))
	}
	for _, index := range []int{1, 2} {
		params := messages[index]["params"].(map[string]any)
		diagnostics := params["diagnostics"].([]any)
		if params["version"] != float64(1) || len(diagnostics) != 1 || diagnostics[0].(map[string]any)["code"] != "VX-LSP001" {
			t.Fatalf("rejected update diagnostic %d = %#v; want VX-LSP001 at preserved version 1", index, params)
		}
	}
	accepted := messages[3]["params"].(map[string]any)
	if accepted["version"] != float64(3) {
		t.Fatalf("accepted change diagnostic version = %#v, want 3", accepted["version"])
	}
	for _, diagnostic := range accepted["diagnostics"].([]any) {
		if diagnostic.(map[string]any)["code"] == "VX-LSP001" {
			t.Fatalf("accepted change did not clear the resource-limit diagnostic: %#v", accepted)
		}
	}
	closed := messages[4]["params"].(map[string]any)
	if len(closed["diagnostics"].([]any)) != 0 {
		t.Fatalf("didClose did not clear diagnostics: %#v", closed)
	}
}

func TestLSPRejectedOpenReplacementPreservesExistingDocument(t *testing.T) {
	uri := "file:///C:/work/replaced.vx"
	doc := &lspDocument{uri: uri, text: []byte("old"), version: 4}
	var output bytes.Buffer
	server := &languageServer{out: &output, documents: map[string]*lspDocument{uri: doc}, maxOpenDocumentBytes: 3}
	params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q,"version":5,"text":"oversized"}}`, uri))
	if problem := server.didOpen(params); problem != nil {
		t.Fatalf("didOpen returned an error: %+v", problem)
	}
	if server.documents[uri] != doc || string(doc.text) != "old" || doc.version != 4 {
		t.Fatalf("rejected replacement changed retained document: %#v", server.documents[uri])
	}
	message, err := readLSPMessage(bufio.NewReader(&output))
	if err != nil {
		t.Fatal(err)
	}
	var notification map[string]any
	if err := json.Unmarshal(message, &notification); err != nil {
		t.Fatal(err)
	}
	paramsOut := notification["params"].(map[string]any)
	if paramsOut["version"] != float64(4) || paramsOut["diagnostics"].([]any)[0].(map[string]any)["code"] != "VX-LSP001" {
		t.Fatalf("rejected replacement notification = %#v", notification)
	}
}

func TestLSPDocumentCountLimitRejectsOnlyNewOpens(t *testing.T) {
	firstURI := "file:///C:/work/count-first.vx"
	secondURI := "file:///C:/work/count-second.vx"
	var input bytes.Buffer
	for _, message := range []string{
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":1,"text":"a"}}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":1,"text":"b"}}}`, secondURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":2,"text":"replacement"}}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, firstURI),
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"version":2,"text":"b"}}}`, secondURI),
	} {
		writeTestLSPMessage(&input, message)
	}
	var output bytes.Buffer
	if err := runLanguageServerWithResourceLimits(&input, &output, 1024, 1); err != nil {
		t.Fatalf("language server transcript: %v", err)
	}
	reader := bufio.NewReader(&output)
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if len(messages) != 5 {
		t.Fatalf("got %d notifications, want open, rejected open, replacement, close and reopened document", len(messages))
	}
	rejected := messages[1]["params"].(map[string]any)
	if rejected["uri"] != secondURI || rejected["diagnostics"].([]any)[0].(map[string]any)["code"] != "VX-LSP001" {
		t.Fatalf("over-limit new document notification = %#v", rejected)
	}
	replacement := messages[2]["params"].(map[string]any)
	if replacement["uri"] != firstURI || replacement["version"] != float64(2) {
		t.Fatalf("replacement at capacity was rejected or lost its new version: %#v", replacement)
	}
	closed := messages[3]["params"].(map[string]any)
	if closed["uri"] != firstURI || len(closed["diagnostics"].([]any)) != 0 {
		t.Fatalf("close at capacity did not release document and clear diagnostics: %#v", closed)
	}
	reopened := messages[4]["params"].(map[string]any)
	if reopened["uri"] != secondURI {
		t.Fatalf("new document was not accepted after close: %#v", reopened)
	}
}

func TestLSPCompletionProtocolUsesCurrentDocumentDeclarations(t *testing.T) {
	uri := "file:///C:/work/completion.vx"
	text := "module app\nfn alpha() {}\nstruct Apple {}\nfn main(alpine: i32) {\n    let almost: i32 = 0\n    if true { let alien: i32 = 1 }\n    { let alone: i32 = 1 }\n    al\n}\n"
	var input bytes.Buffer
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"languageId":"vex","version":1,"text":%q}}}`, uri, text),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/completion","params":{"textDocument":{"uri":%q},"position":{"line":7,"character":6}}}`, uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"textDocument/completion","params":{"textDocument":{"uri":%q},"position":{"line":99,"character":0}}}`, uri),
		`{"jsonrpc":"2.0","id":4,"method":"textDocument/completion","params":{}}`,
		`{"jsonrpc":"2.0","id":5,"method":"shutdown","params":null}`,
		`{"jsonrpc":"2.0","method":"exit","params":null}`,
	} {
		writeTestLSPMessage(&input, message)
	}
	var output bytes.Buffer
	if err := runLanguageServer(&input, &output); err != nil {
		t.Fatalf("language server transcript: %v", err)
	}
	reader := bufio.NewReader(&output)
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, m)
	}
	if len(messages) != 6 {
		t.Fatalf("got %d messages, want initialize, diagnostics, two completions and shutdown: %#v", len(messages), messages)
	}
	caps := messages[0]["result"].(map[string]any)["capabilities"].(map[string]any)
	if caps["completionProvider"] == nil {
		t.Fatalf("completion capability missing: %#v", caps)
	}
	items := lspResponseByID(t, messages, 2)["result"].([]any)
	if len(items) != 3 || items[0].(map[string]any)["label"] != "almost" || items[1].(map[string]any)["label"] != "alpha" || items[2].(map[string]any)["label"] != "alpine" {
		t.Fatalf("completion items = %#v, want sorted visible almost, alpha and alpine, excluding nested alien and alone", items)
	}
	if got := lspResponseByID(t, messages, 3)["result"].([]any); len(got) != 0 {
		t.Fatalf("out of document position should have no suggestions, got %#v", got)
	}
	if lspResponseByID(t, messages, 4)["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("malformed completion request response = %#v", lspResponseByID(t, messages, 4))
	}
}

func TestLSPCompletionIncludesMatchPatternBindingsInArmScope(t *testing.T) {
	uri := "file:///C:/work/pattern-completion.vx"
	text := "module app\nenum Message { Data(i32), Note(i32), Empty }\nfn run(message: Message) {\n    match message {\n        Data(code) if co > 0 => {\n            co\n        },\n        Note(text) => {\n            te\n        },\n        Empty => {\n            Em\n        },\n    }\n}\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	for _, check := range []struct {
		line      int
		character int
		want      string
		absent    []string
	}{
		{line: 5, character: 14, want: "code", absent: []string{"text", "Empty"}},
		{line: 8, character: 14, want: "text", absent: []string{"code", "Empty"}},
		{line: 11, character: 14, absent: []string{"code", "text", "Empty"}},
	} {
		params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, check.line, check.character))
		items, problem := server.completion(params)
		if problem != nil {
			t.Fatalf("completion failed: %+v", problem)
		}
		labels := make(map[string]bool, len(items))
		for _, item := range items {
			labels[item["label"].(string)] = true
		}
		if check.want != "" && !labels[check.want] {
			t.Errorf("pattern binding %q missing from arm completion: %#v", check.want, items)
		}
		for _, absent := range check.absent {
			if labels[absent] {
				t.Errorf("completion at line %d leaked binding/variant %q: %#v", check.line, absent, items)
			}
		}
	}
	file := source.New("pattern-completion.vx", []byte(text))
	offset := strings.Index(text, "if co") + len("if co")
	position := positionAtUTF16(file, offset)
	params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
	items, problem := server.completion(params)
	if problem != nil {
		t.Fatalf("guard completion failed: %+v", problem)
	}
	for _, item := range items {
		if item["label"] == "code" {
			return
		}
	}
	t.Fatalf("pattern binding missing from statement match guard: %#v", items)
}

func TestLSPCompletionIncludesExpressionMatchBindingsInGuardsAndValues(t *testing.T) {
	uri := "file:///C:/work/expression-pattern-completion.vx"
	text := "module app\nenum Message { Data(i32), Note(i32), Empty }\nfn consume(value: i32) -> i32 { return value }\nfn choose(message: Message) -> i32 {\n    return match message {\n        Data(code) if co > 0 => 1,\n        Note(text) => { let temporary: i32 = 0; consume(te) },\n        Empty => 0,\n    }\n}\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	file := source.New("expression-pattern-completion.vx", []byte(text))
	for _, check := range []struct {
		needle string
		want   string
		also   string
		absent string
	}{
		{needle: "if co", want: "code", absent: "text"},
		{needle: "consume(te", want: "text", also: "temporary", absent: "code"},
	} {
		offset := strings.Index(text, check.needle) + len(check.needle)
		position := positionAtUTF16(file, offset)
		params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
		items, problem := server.completion(params)
		if problem != nil {
			t.Fatalf("completion failed at %q: %+v", check.needle, problem)
		}
		labels := make(map[string]bool, len(items))
		for _, item := range items {
			labels[item["label"].(string)] = true
		}
		if !labels[check.want] || (check.also != "" && !labels[check.also]) || labels[check.absent] {
			t.Errorf("completion at %q = %#v; want %q, optional %q, and no %q", check.needle, items, check.want, check.also, check.absent)
		}
	}
}

func TestLSPCompletionIncludesTupleAndStructPatternBindings(t *testing.T) {
	uri := "file:///C:/work/aggregate-pattern-completion.vx"
	text := "module app\nstruct Point { x: i32, y: i32 }\nfn inspect_point(point: Point) {\n    match point {\n        Point { x: horizontal, y: _ } => { hori },\n    }\n}\nfn inspect_pair(pair: (i32, i32)) {\n    match pair {\n        (first, second) => { sec },\n    }\n}\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	file := source.New("aggregate-pattern-completion.vx", []byte(text))
	for _, check := range []struct {
		needle string
		want   string
	}{
		{needle: "{ hori", want: "horizontal"},
		{needle: "{ sec", want: "second"},
	} {
		offset := strings.Index(text, check.needle) + len(check.needle)
		position := positionAtUTF16(file, offset)
		params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
		items, problem := server.completion(params)
		if problem != nil {
			t.Fatalf("completion failed at %q: %+v", check.needle, problem)
		}
		found := false
		for _, item := range items {
			found = found || item["label"] == check.want
		}
		if !found {
			t.Errorf("completion at %q omitted pattern binding %q: %#v", check.needle, check.want, items)
		}
	}
}

func TestLSPCompletionIncludesDirectNamePatternBinding(t *testing.T) {
	uri := "file:///C:/work/name-pattern-completion.vx"
	text := "module app\nfn inspect(value: i32) {\n    match value {\n        captured => {\n            cap\n        },\n    }\n}\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	file := source.New("name-pattern-completion.vx", []byte(text))
	offset := strings.Index(text, "cap\n") + len("cap")
	position := positionAtUTF16(file, offset)
	params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
	items, problem := server.completion(params)
	if problem != nil {
		t.Fatalf("completion failed: %+v", problem)
	}
	for _, item := range items {
		if item["label"] == "captured" {
			return
		}
	}
	t.Fatalf("direct pattern binding missing from completion: %#v", items)
}

func TestLSPCompletionDoesNotFilterUnrelatedEnumVariants(t *testing.T) {
	uri := "file:///C:/work/unrelated-variant-completion.vx"
	text := "module app\nenum Color { Ready, Blue }\nenum Other { Item }\nfn inspect(value: Other) {\n    match value {\n        Ready => {\n            Re\n        },\n    }\n}\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	file := source.New("unrelated-variant-completion.vx", []byte(text))
	offset := strings.Index(text, "Re\n") + len("Re")
	position := positionAtUTF16(file, offset)
	params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
	items, problem := server.completion(params)
	if problem != nil {
		t.Fatalf("completion failed: %+v", problem)
	}
	for _, item := range items {
		if item["label"] == "Ready" {
			return
		}
	}
	t.Fatalf("binding colliding with another enum's variant was filtered: %#v", items)
}

func TestLSPCompletionKeepsPatternNamesWhenSyntaxRecoveryHasNoTypeInfo(t *testing.T) {
	uri := "file:///C:/work/incomplete-pattern-completion.vx"
	text := "module app\nenum Color { Ready, Blue }\nenum Other { Item }\nfn inspect(value: Other) {\n    match value {\n        Ready => {\n            Re\n        },\n"
	server := &languageServer{documents: map[string]*lspDocument{
		uri: {uri: uri, text: []byte(text), version: 1},
	}}
	file := source.New("incomplete-pattern-completion.vx", []byte(text))
	offset := strings.Index(text, "Re\n") + len("Re")
	position := positionAtUTF16(file, offset)
	params := json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, position.Line, position.Character))
	items, problem := server.completion(params)
	if problem != nil {
		t.Fatalf("completion failed: %+v", problem)
	}
	for _, item := range items {
		if item["label"] == "Ready" {
			return
		}
	}
	t.Fatalf("recovered binding was hidden without scrutinee type information: %#v", items)
}

func TestLSPHoverReturnsResolvedLocalTypeAndUTF16Range(t *testing.T) {
	uri := "file:///C:/work/hover.vx"
	text := "module app\nfn main() {\n    let answer: i32 = 42\n    return answer\n}\n"
	var input bytes.Buffer
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"languageId":"vex","version":1,"text":%q}}}`, uri, text),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":%q},"position":{"line":3,"character":14}}}`, uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"textDocument/hover","params":{"textDocument":{"uri":%q},"position":{"line":2,"character":10}}}`, uri),
		`{"jsonrpc":"2.0","id":4,"method":"textDocument/hover","params":{}}`,
		`{"jsonrpc":"2.0","id":5,"method":"shutdown","params":null}`,
		`{"jsonrpc":"2.0","method":"exit","params":null}`,
	} {
		writeTestLSPMessage(&input, message)
	}
	var output bytes.Buffer
	if err := runLanguageServer(&input, &output); err != nil {
		t.Fatalf("language server transcript: %v", err)
	}
	reader := bufio.NewReader(&output)
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if len(messages) != 6 {
		t.Fatalf("got %d messages, want initialize, diagnostics, two hovers, error and shutdown", len(messages))
	}
	caps := messages[0]["result"].(map[string]any)["capabilities"].(map[string]any)
	if caps["hoverProvider"] != true {
		t.Fatalf("hover capability missing: %#v", caps)
	}
	hover := lspResponseByID(t, messages, 2)["result"].(map[string]any)
	contents := hover["contents"].(map[string]any)
	if !strings.Contains(contents["value"].(string), "answer: i32") {
		t.Fatalf("hover content = %#v, want resolved local type", contents)
	}
	rangeValue := hover["range"].(map[string]any)
	start := rangeValue["start"].(map[string]any)
	end := rangeValue["end"].(map[string]any)
	if start["line"] != float64(3) || start["character"] != float64(11) || end["line"] != float64(3) || end["character"] != float64(17) {
		t.Fatalf("hover range = %#v, want line 3 characters 11 through 17", rangeValue)
	}
	declarationHover, ok := lspResponseByID(t, messages, 3)["result"].(map[string]any)
	if !ok {
		t.Fatalf("declaration hover returned no result: %#v", messages[3])
	}
	declarationContents := declarationHover["contents"].(map[string]any)["value"].(string)
	if !strings.Contains(declarationContents, "answer: i32") {
		t.Fatalf("declaration hover content = %q, want answer: i32", declarationContents)
	}
	declarationRange := declarationHover["range"].(map[string]any)
	declarationStart := declarationRange["start"].(map[string]any)
	declarationEnd := declarationRange["end"].(map[string]any)
	if declarationStart["line"] != float64(2) || declarationStart["character"] != float64(8) || declarationEnd["line"] != float64(2) || declarationEnd["character"] != float64(14) {
		t.Fatalf("declaration hover range = %#v, want line 2 characters 8 through 14", declarationRange)
	}
	if lspResponseByID(t, messages, 4)["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("malformed hover request response = %#v", messages[4])
	}
}

func TestLSPFramingUsesUTF8ByteLengthAndBoundsHeaders(t *testing.T) {
	body := `{"jsonrpc":"2.0","method":"initialized","params":{"text":"😀"}}`
	framed := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	got, err := readLSPMessage(bufio.NewReader(strings.NewReader(framed)))
	if err != nil || string(got) != body {
		t.Fatalf("read multibyte JSON body = %q, %v", got, err)
	}
	if _, err := readLSPMessage(bufio.NewReader(strings.NewReader(strings.Repeat("x", 9000)))); err == nil || !strings.Contains(err.Error(), "8192") {
		t.Fatalf("oversized header error = %v", err)
	}
	if _, err := readLSPMessage(bufio.NewReader(strings.NewReader("Content-Length: 16777217\r\n\r\n"))); err == nil || !strings.Contains(err.Error(), "Content-Length") {
		t.Fatalf("oversized message length error = %v", err)
	}
}

func TestLSPCommandRejectsArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"lsp", "unexpected"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "vex lsp takes no arguments") {
		t.Fatalf("lsp argument validation: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestLSPSemanticTokensUseStandardDeltaEncoding(t *testing.T) {
	uri := "file:///memory.vx"
	doc := &lspDocument{uri: uri, version: 1, text: []byte("// note\nfn main() { let value = \"😀\"; return value + 1; }\n")}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: doc}}
	result, problem := server.semanticTokens(json.RawMessage(`{"textDocument":{"uri":"file:///memory.vx"}}`))
	if problem != nil {
		t.Fatalf("semantic tokens: %+v", problem)
	}
	data := result["data"].([]int)
	if len(data)%5 != 0 {
		t.Fatalf("semantic token data has %d integers, not 5-tuples: %v", len(data), data)
	}
	wantTypes := []int{15, 13, 11, 13, 8, 18, 16, 13, 8, 18, 17}
	if len(data)/5 != len(wantTypes) {
		t.Fatalf("got %d semantic tokens, want %d: %v", len(data)/5, len(wantTypes), data)
	}
	line, character := 0, 0
	var absolute []absoluteSemanticToken
	for i := 0; i < len(data); i += 5 {
		deltaLine, deltaCharacter := data[i], data[i+1]
		line += deltaLine
		if deltaLine == 0 {
			character += deltaCharacter
		} else {
			character = deltaCharacter
		}
		absolute = append(absolute, absoluteSemanticToken{line: line, character: character, length: data[i+2], tokenType: data[i+3]})
		if data[i+3] != wantTypes[i/5] {
			t.Fatalf("token %d type = %d, want %d", i/5, data[i+3], wantTypes[i/5])
		}
	}
	if absolute[6].length != 4 {
		t.Fatalf("quoted astral string token UTF-16 length = %d, want 4", absolute[6].length)
	}
}

func TestLSPSemanticTokensUseResolvedDeclarationsAndReferences(t *testing.T) {
	uri := "file:///memory.vx"
	text := "module app\nimport \"palette\" as p\nstruct Point { x: i32 }\nenum Color { Red, Blue, Named(i32) }\nimpl Point { fn get(self: ref Point) -> i32 { return self.x } }\nfn helper(parameter: i32) -> i32 { return parameter }\nfn identity<T>(value: T) -> T { return value }\nfn show(value: p.Color) {}\nfn main() -> i32 { let point: Point = Point { x: helper(1) }; let typedPoint = identity::<Point>(Point { x: helper(2) }); let color = Color.Red; let payload = Color.Named(3); return point.x + point.get() }\n"
	doc := &lspDocument{uri: uri, version: 1, text: []byte(text)}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: doc}}
	result, problem := server.semanticTokens(json.RawMessage(`{"textDocument":{"uri":"file:///memory.vx"}}`))
	if problem != nil {
		t.Fatalf("semantic tokens: %+v", problem)
	}
	data := result["data"].([]int)
	file := sourceForLSP(text)
	for _, test := range []struct {
		needle string
		after  string
		want   int
	}{
		{"Point", "struct ", 5},
		{"x", "struct Point { ", 9},
		{"i32", "x: ", 1},
		{"Red", "enum Color { ", 10},
		{"Named", "enum Color { Red, Blue, ", 10},
		{"get", "impl Point { fn ", 12},
		{"Point", "self: ref ", 1},
		{"helper", "fn ", 11},
		{"parameter", "helper(", 7},
		{"helper", "Point { x: ", 11},
		{"T", "identity<", 6},
		{"T", "identity<T>(value: ", 6},
		{"T", "identity<T>(value: T) -> ", 6},
		{"p", "import \"palette\" as ", 0},
		{"Color", "value: p.", 1},
		{"Point", "let point: ", 1},
		{"Point", "let point: Point = ", 1},
		{"Point", "identity::<", 1},
		{"Color", "let color = ", 1},
		{"Red", "Color.", 10},
		{"Named", "let payload = Color.", 10},
		{"x", "point.", 9},
		{"get", "point.x + point.", 12},
	} {
		needleOffset := strings.Index(text, test.after)
		if needleOffset < 0 {
			t.Fatalf("test prefix %q not found", test.after)
		}
		needleOffset += len(test.after)
		needleOffset = strings.Index(text[needleOffset:], test.needle) + needleOffset
		position := positionAtUTF16(file, needleOffset)
		got, ok := semanticTypeAt(data, position.Line, position.Character)
		if !ok || got != test.want {
			t.Errorf("token %q after %q has semantic type %d (present=%t), want %d", test.needle, test.after, got, ok, test.want)
		}
	}
}

func TestLSPDefinitionResolvesLocalAndResolvedDeclarations(t *testing.T) {
	uri := "file:///memory.vx"
	text := "module app\nstruct Point { x: i32 }\nenum Color { Red, Blue }\nimpl Point { fn get(self: ref Point) -> i32 { return self.x } }\nfn helper(value: i32) -> i32 { return value }\nfn main() -> i32 { let point = Point { x: helper(1) }; let color = Color.Red; return point.x + point.get() }\n"
	doc := &lspDocument{uri: uri, version: 1, text: []byte(text)}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: doc}}
	checks := []struct {
		label, reference, declaration string
	}{
		{"parameter", "return value", "value: i32"},
		{"function call", "helper(1)", "fn helper"},
		{"field access", "point.x +", "x: i32"},
		{"method call", "point.get()", "fn get"},
		{"enum variant", "Color.Red", "Red, Blue"},
		{"local reference", "point.x +", "let point"},
		{"type reference", "let point = Point", "struct Point"},
	}
	for _, check := range checks {
		t.Run(check.label, func(t *testing.T) {
			refOffset := strings.Index(text, check.reference)
			declOffset := strings.Index(text, check.declaration)
			if refOffset < 0 || declOffset < 0 {
				t.Fatalf("test source is missing reference %q or declaration %q", check.reference, check.declaration)
			}
			name := ""
			switch check.label {
			case "parameter", "local reference":
				name = check.reference[strings.LastIndex(check.reference, " ")+1:]
				if check.label == "parameter" {
					name = "value"
				} else {
					name = "point"
				}
			case "type reference":
				name = "Point"
			case "function call":
				name = "helper"
			case "field access":
				name = "x"
			case "method call":
				name = "get"
			case "enum variant":
				name = "Red"
			}
			nameOffset := refOffset + strings.Index(text[refOffset:], name)
			result, problem := server.definition(json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, uri, positionAtUTF16(source.New(uri, doc.text), nameOffset).Line, positionAtUTF16(source.New(uri, doc.text), nameOffset).Character)))
			if problem != nil {
				t.Fatalf("definition request: %+v", problem)
			}
			if len(result) != 1 {
				t.Fatalf("definition locations = %#v, want one", result)
			}
			got := result[0].Range
			wantStart := declOffset + strings.Index(text[declOffset:], name)
			file := source.New(uri, doc.text)
			want := lspRange{Start: positionAtUTF16(file, wantStart), End: positionAtUTF16(file, wantStart+len(name))}
			if result[0].URI != uri || got != want {
				t.Fatalf("definition = %#v range %#v, want %q %#v", result[0].URI, got, uri, want)
			}
		})
	}
}

func TestLSPReferencesUseResolvedTargets(t *testing.T) {
	uri := "file:///memory.vx"
	text := "module app\nstruct Point { x: i32 }\nenum Color { Red, Blue }\nimpl Point { fn get(self: ref Point) -> i32 { return self.x } }\nfn helper(value: i32) -> i32 { return value }\nfn main() -> i32 { let point = Point { x: helper(1) }; let color = Color.Red; return point.x + point.get() }\n"
	doc := &lspDocument{uri: uri, version: 1, text: []byte(text)}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: doc}}
	tests := []struct {
		name, selected, symbol string
		includeDecl            bool
		wantPhrases            []string
	}{
		{"local without declaration", "let point", "point", false, []string{"point.x", "point.get()"}},
		{"local with declaration", "let point", "point", true, []string{"let point", "point.x", "point.get()"}},
		{"function references", "fn helper", "helper", false, []string{"helper(1)"}},
		{"method references", "fn get", "get", false, []string{"point.get()"}},
		{"field references", "x: i32", "x", false, []string{"self.x", "point.x"}},
		{"enum variant references", "Red, Blue", "Red", false, []string{"Color.Red"}},
		{"type references", "struct Point", "Point", false, []string{"impl Point", "ref Point", "point = Point {"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			selectedOffset := strings.Index(text, test.selected)
			selectedOffset += strings.Index(test.selected, test.symbol)
			position := positionAtUTF16(source.New(uri, doc.text), selectedOffset)
			params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": uri}, "position": position, "context": map[string]any{"includeDeclaration": test.includeDecl}})
			locations, problem := server.references(params)
			if problem != nil {
				t.Fatalf("references request: %+v", problem)
			}
			if len(locations) != len(test.wantPhrases) {
				t.Fatalf("got %d reference locations, want %d: %#v", len(locations), len(test.wantPhrases), locations)
			}
			for index, phrase := range test.wantPhrases {
				offset := strings.Index(text, phrase) + strings.Index(phrase, test.symbol)
				want := lspRange{Start: positionAtUTF16(source.New(uri, doc.text), offset), End: positionAtUTF16(source.New(uri, doc.text), offset+len(test.symbol))}
				if locations[index].URI != uri || locations[index].Range != want {
					t.Fatalf("location %d = %#v, want %q %#v", index, locations[index], uri, want)
				}
			}
		})
	}
}

func TestLSPDefinitionAndReferencesCrossSiblingFiles(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers.vx")
	extraPath := filepath.Join(directory, "extra.vx")
	mainText := "module app\nfn main() -> i32 { let device = Device { serial: helper(1) }; return device.id() }\n"
	helperText := "module app\nstruct Device { serial: i32 }\nimpl Device { fn id(self: ref Device) -> i32 { return self.serial } }\nfn helper(value: i32) -> i32 { return value }\n"
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(helperText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extraPath, []byte("module app\nfn disk_only() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI := fileURIForPath(mainPath)
	helperURI := fileURIForPath(helperPath)
	extraURI := fileURIForPath(extraPath)
	extraText := "module app\nfn extra(device: Device) -> i32 { return helper(device.serial) }\n"
	server := &languageServer{
		out: &bytes.Buffer{},
		documents: map[string]*lspDocument{
			mainURI:   {uri: mainURI, version: 1, text: []byte(mainText)},
			helperURI: {uri: helperURI, version: 1, text: []byte(helperText)},
			extraURI:  {uri: extraURI, version: 2, text: []byte(extraText)},
		},
	}

	mainFile := source.New(mainPath, []byte(mainText))
	mainRef := strings.Index(mainText, "helper(1)")
	mainPosition := positionAtUTF16(mainFile, mainRef)
	locations, problem := server.definition(json.RawMessage(fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, mainURI, mainPosition.Line, mainPosition.Character)))
	if problem != nil {
		t.Fatalf("cross-file definition request: %+v", problem)
	}
	helperDecl := strings.Index(helperText, "helper")
	wantDefinition := lspRange{Start: positionAtUTF16(source.New(helperPath, []byte(helperText)), helperDecl), End: positionAtUTF16(source.New(helperPath, []byte(helperText)), helperDecl+len("helper"))}
	if len(locations) != 1 || locations[0].URI != helperURI || locations[0].Range != wantDefinition {
		t.Fatalf("cross-file definition = %#v, want %s %#v", locations, helperURI, wantDefinition)
	}
	definitionChecks := []struct {
		label, referenceURI, referenceText, referenceNeedle string
		declarationURI, declarationText, declarationNeedle  string
		name                                                string
	}{
		{"type", mainURI, mainText, "Device {", helperURI, helperText, "struct Device", "Device"},
		{"field", extraURI, extraText, "device.serial", helperURI, helperText, "serial: i32", "serial"},
		{"method", mainURI, mainText, "device.id()", helperURI, helperText, "fn id", "id"},
	}
	for _, check := range definitionChecks {
		t.Run(check.label, func(t *testing.T) {
			referenceOffset := strings.Index(check.referenceText, check.referenceNeedle) + strings.Index(check.referenceNeedle, check.name)
			position := positionAtUTF16(source.New(check.referenceURI, []byte(check.referenceText)), referenceOffset)
			params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": check.referenceURI}, "position": position})
			result, problem := server.definition(params)
			if problem != nil {
				t.Fatalf("definition request: %+v", problem)
			}
			declarationOffset := strings.Index(check.declarationText, check.declarationNeedle) + strings.Index(check.declarationNeedle, check.name)
			declarationFile := source.New(check.declarationURI, []byte(check.declarationText))
			want := lspRange{Start: positionAtUTF16(declarationFile, declarationOffset), End: positionAtUTF16(declarationFile, declarationOffset+len(check.name))}
			if len(result) != 1 || result[0].URI != check.declarationURI || result[0].Range != want {
				t.Fatalf("definition = %#v, want %s %#v", result, check.declarationURI, want)
			}
		})
	}

	declarationPosition := positionAtUTF16(source.New(helperPath, []byte(helperText)), helperDecl)
	params, _ := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": helperURI},
		"position":     declarationPosition,
		"context":      map[string]any{"includeDeclaration": true},
	})
	references, problem := server.references(params)
	if problem != nil {
		t.Fatalf("cross-file references request: %+v", problem)
	}
	wantReferences := map[string]lspRange{
		helperURI: wantDefinition,
		mainURI: {
			Start: positionAtUTF16(mainFile, mainRef),
			End:   positionAtUTF16(mainFile, mainRef+len("helper")),
		},
		extraURI: {
			Start: positionAtUTF16(source.New(extraPath, []byte(extraText)), strings.Index(extraText, "helper(device")),
			End:   positionAtUTF16(source.New(extraPath, []byte(extraText)), strings.Index(extraText, "helper(device")+len("helper")),
		},
	}
	if len(references) != len(wantReferences) {
		t.Fatalf("cross-file references = %#v, want %d locations", references, len(wantReferences))
	}
	for _, reference := range references {
		if want, ok := wantReferences[reference.URI]; !ok || reference.Range != want {
			t.Errorf("unexpected cross-file reference: %#v", reference)
		}
	}
}

func TestLSPDefinitionAndReferencesCrossImportedOnDiskModule(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers", "helpers.vx")
	mainText := "module app\nimport \"helpers\"\nfn main() -> i32 { return helpers.answer() }\n"
	helperText := "module helpers\npub fn answer() -> i32 { return 42 }\npub fn relay() -> i32 { return answer() }\n"
	if err := os.MkdirAll(filepath.Dir(helperPath), 0700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{mainPath: mainText, helperPath: helperText} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mainURI, helperURI := fileURIForPath(mainPath), fileURIForPath(helperPath)
	server := &languageServer{documents: map[string]*lspDocument{
		mainURI: {uri: mainURI, version: 1, text: []byte(mainText)},
	}}
	mainFile := source.New(mainPath, []byte(mainText))
	callOffset := strings.Index(mainText, "answer()")
	position := positionAtUTF16(mainFile, callOffset)
	params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": mainURI}, "position": position})
	locations, problem := server.definition(params)
	if problem != nil {
		t.Fatalf("imported module definition request: %+v", problem)
	}
	helperFile := source.New(helperPath, []byte(helperText))
	declarationOffset := strings.Index(helperText, "answer")
	wantDefinition := lspRange{Start: positionAtUTF16(helperFile, declarationOffset), End: positionAtUTF16(helperFile, declarationOffset+len("answer"))}
	if len(locations) != 1 || locations[0].URI != helperURI || locations[0].Range != wantDefinition {
		t.Fatalf("imported module definition = %#v, want %s %#v", locations, helperURI, wantDefinition)
	}
	params, _ = json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": helperURI},
		"position":     positionAtUTF16(helperFile, declarationOffset),
		"context":      map[string]any{"includeDeclaration": true},
	})
	server.documents[helperURI] = &lspDocument{uri: helperURI, version: 1, text: []byte(helperText)}
	references, problem := server.references(params)
	if problem != nil {
		t.Fatalf("imported module references request: %+v", problem)
	}
	mainCallRange := lspRange{
		Start: positionAtUTF16(mainFile, callOffset),
		End:   positionAtUTF16(mainFile, callOffset+len("answer")),
	}
	relayOffset := strings.LastIndex(helperText, "answer()")
	relayRange := lspRange{Start: positionAtUTF16(helperFile, relayOffset), End: positionAtUTF16(helperFile, relayOffset+len("answer"))}
	if len(references) != 3 {
		t.Fatalf("imported module references = %#v, want declaration and two calls", references)
	}
	seenDefinition, seenMainCall, seenRelayCall := false, false, false
	for _, reference := range references {
		if reference.URI == helperURI && reference.Range == wantDefinition {
			seenDefinition = true
		} else if reference.URI == mainURI && reference.Range == mainCallRange {
			seenMainCall = true
		} else if reference.URI == helperURI && reference.Range == relayRange {
			seenRelayCall = true
		} else {
			t.Errorf("unexpected imported reference: %#v", reference)
		}
	}
	if !seenDefinition || !seenMainCall || !seenRelayCall {
		t.Fatalf("missing imported references: declaration=%v main-call=%v relay-call=%v", seenDefinition, seenMainCall, seenRelayCall)
	}
}

func TestLSPImportedProjectDiagnosticsUseDirtyBuffers(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers", "helpers.vx")
	extraPath := filepath.Join(directory, "helpers", "support.vx")
	mainText := "module app\nimport \"helpers\"\nfn main() -> i32 { return helpers.answer() }\n"
	diskHelper := "module helpers\npub fn answer() -> i32 { return 42 }\n"
	openHelper := "module helpers\npub fn answer() -> i32 { return missing }\n"
	extraText := "module helpers\npub fn support() -> i32 { return disk_missing }\n"
	if err := os.MkdirAll(filepath.Dir(helperPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(diskHelper), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extraPath, []byte(extraText), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, helperURI, extraURI := fileURIForPath(mainPath), fileURIForPath(helperPath), fileURIForPath(extraPath)
	mainDoc := &lspDocument{uri: mainURI, version: 3, text: []byte(mainText)}
	helperDoc := &lspDocument{uri: helperURI, version: 8, text: []byte(openHelper)}
	var output bytes.Buffer
	server := &languageServer{out: &output, documents: map[string]*lspDocument{mainURI: mainDoc, helperURI: helperDoc}}
	server.publishDiagnostics(mainDoc)
	messages := readLSPNotifications(t, bufio.NewReader(&output))
	if len(messages) != 3 {
		t.Fatalf("imported workspace diagnostic notifications = %d, want both open files and one unopened import sibling: %#v", len(messages), messages)
	}
	var foundUnsavedError, foundUnopenedError, unopenedHasNoVersion bool
	for _, message := range messages {
		params := message["params"].(map[string]any)
		if params["uri"] == extraURI {
			_, unopenedHasNoVersion = params["version"]
			for _, raw := range params["diagnostics"].([]any) {
				diagnostic := raw.(map[string]any)
				if diagnostic["code"] == "VX-T008" && strings.Contains(diagnostic["message"].(string), "disk_missing") {
					foundUnopenedError = true
				}
			}
			continue
		}
		if params["uri"] != helperURI {
			continue
		}
		if params["version"] != float64(8) {
			t.Errorf("helper diagnostics version = %#v, want 8", params["version"])
		}
		for _, raw := range params["diagnostics"].([]any) {
			diagnostic := raw.(map[string]any)
			if diagnostic["code"] == "VX-T008" && strings.Contains(diagnostic["message"].(string), "missing") {
				foundUnsavedError = true
			}
		}
	}
	if !foundUnsavedError {
		t.Fatalf("diagnostics ignored unsaved imported buffer: %#v", messages)
	}
	if !foundUnopenedError || unopenedHasNoVersion {
		t.Fatalf("unopened imported file diagnostics = %#v, want disk diagnostic without a version field", messages)
	}
}

func TestLSPDiagnosticsClearForFilesRemovedFromImportedGraph(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers", "helpers.vx")
	mainText := "module app\nimport \"helpers\"\nfn main() -> i32 { return helpers.answer() }\n"
	updatedMain := "module app\nfn main() -> i32 { return 42 }\n"
	helperText := "module helpers\npub fn answer() -> i32 { return missing }\n"
	if err := os.MkdirAll(filepath.Dir(helperPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(helperText), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, helperURI := fileURIForPath(mainPath), fileURIForPath(helperPath)
	doc := &lspDocument{uri: mainURI, version: 1, text: []byte(mainText)}
	var output bytes.Buffer
	server := &languageServer{out: &output, documents: map[string]*lspDocument{mainURI: doc}}
	server.publishDiagnostics(doc)
	initial := readLSPNotifications(t, bufio.NewReader(&output))
	var foundHelperError bool
	for _, message := range initial {
		params := message["params"].(map[string]any)
		if params["uri"] != helperURI {
			continue
		}
		for _, raw := range params["diagnostics"].([]any) {
			diagnostic := raw.(map[string]any)
			foundHelperError = foundHelperError || diagnostic["code"] == "VX-T008"
		}
	}
	if !foundHelperError {
		t.Fatalf("initial imported-file error was not published: %#v", initial)
	}

	output.Reset()
	doc.text = []byte(updatedMain)
	doc.version = 2
	server.publishDiagnostics(doc)
	updated := readLSPNotifications(t, bufio.NewReader(&output))
	var clearedHelper bool
	for _, message := range updated {
		params := message["params"].(map[string]any)
		if params["uri"] == helperURI && len(params["diagnostics"].([]any)) == 0 {
			clearedHelper = true
		}
	}
	if !clearedHelper {
		t.Fatalf("diagnostics for removed import were not cleared: %#v", updated)
	}
}

func TestLSPNavigationDoesNotCrossSiblingModuleBoundary(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	otherPath := filepath.Join(directory, "other.vx")
	mainText := "module app\nfn main() -> i32 { return helper() }\n"
	otherText := "module other\nfn helper() -> i32 { return 42 }\n"
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte(otherText), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, otherURI := fileURIForPath(mainPath), fileURIForPath(otherPath)
	server := &languageServer{
		out: &bytes.Buffer{},
		documents: map[string]*lspDocument{
			mainURI:  {uri: mainURI, text: []byte(mainText)},
			otherURI: {uri: otherURI, text: []byte(otherText)},
		},
	}
	file := source.New(mainPath, []byte(mainText))
	position := positionAtUTF16(file, strings.Index(mainText, "helper"))
	params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": mainURI}, "position": position})
	locations, problem := server.definition(params)
	if problem != nil {
		t.Fatalf("definition request: %+v", problem)
	}
	if len(locations) != 0 {
		t.Fatalf("definition crossed a module boundary: %#v", locations)
	}
}

func TestLSPWorkspaceDiagnosticsUseOpenSiblingBuffers(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers.vx")
	mainText := "module app\nfn main() -> i32 { return helper() }\n"
	diskHelper := "module app\nfn helper() -> i32 { return disk_missing }\n"
	openHelper := "module app\nfn helper() -> i32 { return missing }\n"
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(diskHelper), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, helperURI := fileURIForPath(mainPath), fileURIForPath(helperPath)
	mainDoc := &lspDocument{uri: mainURI, version: 1, text: []byte(mainText)}
	helperDoc := &lspDocument{uri: helperURI, version: 2, text: []byte(openHelper)}
	var output bytes.Buffer
	server := &languageServer{out: &output, documents: map[string]*lspDocument{mainURI: mainDoc, helperURI: helperDoc}}
	server.publishDiagnostics(mainDoc)
	reader := bufio.NewReader(&output)
	messages := readLSPNotifications(t, reader)
	if len(messages) != 2 {
		t.Fatalf("workspace diagnostic notifications = %d, want both open siblings", len(messages))
	}
	var foundOpenBufferError bool
	for _, message := range messages {
		params := message["params"].(map[string]any)
		if params["uri"] == helperURI {
			if params["version"] != float64(2) {
				t.Errorf("helper diagnostics version = %#v, want 2", params["version"])
			}
			diagnostics := params["diagnostics"].([]any)
			for _, raw := range diagnostics {
				diagnostic := raw.(map[string]any)
				if diagnostic["code"] == "VX-T008" && strings.Contains(diagnostic["message"].(string), "missing") {
					foundOpenBufferError = true
				}
			}
		}
	}
	if !foundOpenBufferError {
		t.Fatalf("unsaved sibling diagnostic was not published: %#v", messages)
	}

	output.Reset()
	params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": helperURI}})
	if problem := server.didClose(params); problem != nil {
		t.Fatalf("didClose: %+v", problem)
	}
	messages = readLSPNotifications(t, bufio.NewReader(&output))
	if len(messages) != 2 {
		t.Fatalf("close refresh notifications = %d, want refreshed remaining and closed sibling diagnostics", len(messages))
	}
	var sawClosedDiskFile bool
	for _, message := range messages {
		params := message["params"].(map[string]any)
		if params["uri"] == mainURI && len(params["diagnostics"].([]any)) != 0 {
			t.Errorf("disk contents were not reanalyzed after closing dirty sibling: %#v", params)
		}
		if params["uri"] == helperURI {
			if _, hasVersion := params["version"]; hasVersion {
				t.Errorf("closed sibling diagnostics unexpectedly include an open-document version: %#v", params)
			}
			for _, raw := range params["diagnostics"].([]any) {
				diagnostic := raw.(map[string]any)
				if diagnostic["code"] == "VX-T008" && strings.Contains(diagnostic["message"].(string), "disk_missing") {
					sawClosedDiskFile = true
				}
			}
		}
	}
	if !sawClosedDiskFile {
		t.Fatalf("closed document was not refreshed from erroneous on-disk source: %#v", messages)
	}
}

func TestLSPRenameUpdatesResolvedSymbolAcrossSiblingFiles(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers.vx")
	diskPath := filepath.Join(directory, "disk.vx")
	mainText := "module app\nfn main() -> i32 { return helper(1) }\n"
	helperText := "module app\nfn helper(value: i32) -> i32 { return value }\nfn extra() -> i32 { return helper(2) }\n"
	diskText := "module app\nfn disk() -> i32 { return helper(3) }\n"
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(helperText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, []byte(diskText), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, helperURI := fileURIForPath(mainPath), fileURIForPath(helperPath)
	diskURI := fileURIForPath(diskPath)
	server := &languageServer{documents: map[string]*lspDocument{
		mainURI:   {uri: mainURI, version: 1, text: []byte(mainText)},
		helperURI: {uri: helperURI, version: 2, text: []byte(helperText)},
	}}
	position := positionAtUTF16(source.New(mainPath, []byte(mainText)), strings.Index(mainText, "helper(1)"))
	params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": mainURI}, "position": position, "newName": "lookup"})
	edit, problem := server.rename(params)
	if problem != nil {
		t.Fatalf("rename request: %+v", problem)
	}
	if len(edit.Changes[mainURI]) != 1 || len(edit.Changes[helperURI]) != 2 || len(edit.Changes[diskURI]) != 1 {
		t.Fatalf("rename edits = %#v, want one main-file, two helper-file, and one unopened disk-file edit", edit.Changes)
	}
	for uri, original := range map[string]string{mainURI: mainText, helperURI: helperText, diskURI: diskText} {
		path, err := filePathFromURI(uri)
		if err != nil {
			t.Fatal(err)
		}
		file := source.New(path, []byte(original))
		updated := append([]byte(nil), file.Text...)
		for _, change := range edit.Changes[uri] {
			start := byteOffsetAtUTF16(file, change.Range.Start)
			end := byteOffsetAtUTF16(file, change.Range.End)
			updated = append(append(append([]byte(nil), updated[:start]...), change.NewText...), updated[end:]...)
		}
		if strings.Contains(string(updated), "helper") || !strings.Contains(string(updated), "lookup") {
			t.Errorf("rename result for %s = %q", uri, updated)
		}
	}
}

func TestLSPRenameUpdatesResolvedSymbolAcrossImportedModulesWithDirtyBuffer(t *testing.T) {
	directory := t.TempDir()
	mainPath := filepath.Join(directory, "main.vx")
	helperPath := filepath.Join(directory, "helpers", "helpers.vx")
	mainText := "module app\nimport \"helpers\"\nfn main() -> i32 { return helpers.answer() }\n"
	diskHelper := "module helpers\npub fn answer() -> i32 { return 42 }\npub fn relay() -> i32 { return answer() }\n"
	openHelper := "module helpers\npub fn answer() -> i32 { return 43 }\npub fn relay() -> i32 { return answer() }\n"
	if err := os.MkdirAll(filepath.Dir(helperPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte(mainText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte(diskHelper), 0600); err != nil {
		t.Fatal(err)
	}
	mainURI, helperURI := fileURIForPath(mainPath), fileURIForPath(helperPath)
	server := &languageServer{documents: map[string]*lspDocument{
		mainURI:   {uri: mainURI, version: 1, text: []byte(mainText)},
		helperURI: {uri: helperURI, version: 4, text: []byte(openHelper)},
	}}
	mainPosition := positionAtUTF16(source.New(mainPath, []byte(mainText)), strings.Index(mainText, "answer()"))
	params, _ := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     mainPosition,
		"newName":      "lookup",
	})
	edit, problem := server.rename(params)
	if problem != nil {
		t.Fatalf("cross-import rename request: %+v", problem)
	}
	if len(edit.Changes[mainURI]) != 1 || len(edit.Changes[helperURI]) != 2 {
		t.Fatalf("cross-import rename edits = %#v, want one caller and declaration/reference in dirty imported buffer", edit.Changes)
	}
	for uri, original := range map[string]string{mainURI: mainText, helperURI: openHelper} {
		path, err := filePathFromURI(uri)
		if err != nil {
			t.Fatal(err)
		}
		file := source.New(path, []byte(original))
		updated := append([]byte(nil), file.Text...)
		for _, change := range edit.Changes[uri] {
			start := byteOffsetAtUTF16(file, change.Range.Start)
			end := byteOffsetAtUTF16(file, change.Range.End)
			updated = append(append(append([]byte(nil), updated[:start]...), change.NewText...), updated[end:]...)
		}
		if strings.Contains(string(updated), "answer") || !strings.Contains(string(updated), "lookup") {
			t.Errorf("cross-import rename result for %s = %q", uri, updated)
		}
	}
}

func TestLSPRenameRejectsKeywordsAndBindingChanges(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "main.vx")
	text := "module app\nfn helper() -> i32 { return 42 }\nfn lookup() -> i32 { return helper() }\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	uri := fileURIForPath(path)
	doc := &lspDocument{uri: uri, version: 1, text: []byte(text)}
	server := &languageServer{documents: map[string]*lspDocument{uri: doc}}
	position := positionAtUTF16(source.New(path, []byte(text)), strings.Index(text, "helper()"))
	for _, newName := range []string{"fn", "lookup"} {
		params, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": uri}, "position": position, "newName": newName})
		if _, problem := server.rename(params); problem == nil {
			t.Errorf("rename to %q should be rejected", newName)
		}
	}

	localPath := filepath.Join(directory, "local.vx")
	localText := "module local\nfn main() -> i32 { let value = 40i32; { let result = 1i32; let _ = value }; return value }\n"
	if err := os.WriteFile(localPath, []byte(localText), 0600); err != nil {
		t.Fatal(err)
	}
	localURI := fileURIForPath(localPath)
	localDoc := &lspDocument{uri: localURI, version: 1, text: []byte(localText)}
	localServer := &languageServer{documents: map[string]*lspDocument{localURI: localDoc}}
	localPosition := positionAtUTF16(source.New(localPath, []byte(localText)), strings.Index(localText, "value"))
	localParams, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": localURI}, "position": localPosition, "newName": "result"})
	if _, problem := localServer.rename(localParams); problem == nil || !strings.Contains(problem.message, "symbol resolution") {
		t.Fatalf("rename that would capture a use should be rejected for changed resolution: problem=%+v diagnostics=%+v", problem, localServer.analyzeDocument(localDoc, localPath).diagnostics)
	}
}

func readLSPNotifications(t *testing.T, reader *bufio.Reader) []map[string]any {
	t.Helper()
	var messages []map[string]any
	for {
		body, err := readLSPMessage(reader)
		if err == io.EOF {
			return messages
		}
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
}

func TestLSPTypeNamesStayVariablesOutsideTypePositions(t *testing.T) {
	uri := "file:///memory.vx"
	text := "module app\nfn use(value: i32) -> i32 { let other = i32; return value as i32 }\n"
	doc := &lspDocument{uri: uri, version: 1, text: []byte(text)}
	server := &languageServer{out: &bytes.Buffer{}, documents: map[string]*lspDocument{uri: doc}}
	result, problem := server.semanticTokens(json.RawMessage(`{"textDocument":{"uri":"file:///memory.vx"}}`))
	if problem != nil {
		t.Fatalf("semantic tokens: %+v", problem)
	}
	data := result["data"].([]int)
	file := sourceForLSP(text)
	for _, test := range []struct {
		prefix string
		want   int
	}{
		{"value: ", 1},
		{"other = ", 8},
		{"return value as ", 1},
	} {
		offset := strings.Index(text, test.prefix)
		if offset < 0 {
			t.Fatalf("prefix %q not found", test.prefix)
		}
		offset += len(test.prefix)
		position := positionAtUTF16(file, offset)
		got, ok := semanticTypeAt(data, position.Line, position.Character)
		if !ok || got != test.want {
			t.Errorf("i32 after %q has semantic type %d (present=%t), want %d", test.prefix, got, ok, test.want)
		}
	}
}

func semanticTypeAt(data []int, targetLine, targetCharacter int) (int, bool) {
	line, character := 0, 0
	for i := 0; i+4 < len(data); i += 5 {
		deltaLine, deltaCharacter := data[i], data[i+1]
		line += deltaLine
		if deltaLine == 0 {
			character += deltaCharacter
		} else {
			character = deltaCharacter
		}
		if line == targetLine && character == targetCharacter {
			return data[i+3], true
		}
	}
	return 0, false
}

func sourceForLSP(text string) *source.File {
	return source.New("memory.vx", []byte(text))
}

func writeTestLSPMessage(writer io.Writer, body string) {
	_, _ = fmt.Fprintf(writer, "Content-Length: %d\r\n\r\n%s", len(body), body)
}
