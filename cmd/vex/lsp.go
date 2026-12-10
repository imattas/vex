package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	vexformat "vex/compiler/format"
	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/session"
	"vex/compiler/source"
)

const maxLSPMessageBytes = 16 << 20
const maxLSPOpenDocumentBytes = 64 << 20
const maxLSPInFlightRequests = 64
const maxLSPConcurrentRequests = 4

type lspDocument struct {
	uri     string
	text    []byte
	version int
}

type languageServer struct {
	in        *bufio.Reader
	out       io.Writer
	documents map[string]*lspDocument
	// maxOpenDocumentBytes is configurable for focused tests. Zero selects the
	// production ceiling.
	maxOpenDocumentBytes int64
	// maxOpenDocuments is configurable for focused tests. Zero selects the
	// production ceiling.
	maxOpenDocuments int
	shutdown         bool
	exited           bool
	writeErr         error
	diagnosticSets   map[string]map[string]struct{}
	requestContext   context.Context
	writeMu          *sync.Mutex
	requestMu        *sync.Mutex
	requestCancels   map[string]context.CancelFunc
	requestWG        *sync.WaitGroup
	requestSlots     chan struct{}
	asyncErrMu       *sync.Mutex
	asyncErr         error
	stopping         bool
	requestGate      func(context.Context)
}

const (
	maxLSPModuleFiles           = 2048
	maxLSPModuleBytes           = 64 << 20
	maxLSPProjectRootCandidates = 32
	maxLSPOpenDocuments         = 4096
)

type lspAnalysis struct {
	files       map[string]*source.File
	tokens      map[string][]lexer.Token
	program     *parser.Program
	typed       *sema.Result
	diagnostics []session.Diagnostic
	projectRoot string
}

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"`
	Code     string   `json:"code"`
	Source   string   `json:"source"`
	Message  string   `json:"message"`
}

func runLanguageServer(input io.Reader, output io.Writer) error {
	return runLanguageServerWithResourceLimits(input, output, maxLSPOpenDocumentBytes, maxLSPOpenDocuments)
}

func runLanguageServerWithOpenDocumentLimit(input io.Reader, output io.Writer, openDocumentLimit int64) error {
	return runLanguageServerWithResourceLimits(input, output, openDocumentLimit, maxLSPOpenDocuments)
}

func runLanguageServerWithResourceLimits(input io.Reader, output io.Writer, openDocumentLimit int64, openDocumentCountLimit int) error {
	server := &languageServer{
		in: bufio.NewReader(input), out: output, documents: make(map[string]*lspDocument),
		maxOpenDocumentBytes: openDocumentLimit, maxOpenDocuments: openDocumentCountLimit,
		writeMu: &sync.Mutex{}, requestMu: &sync.Mutex{}, requestCancels: make(map[string]context.CancelFunc),
		requestWG: &sync.WaitGroup{}, requestSlots: make(chan struct{}, maxLSPConcurrentRequests), asyncErrMu: &sync.Mutex{},
	}
	return runLanguageServerLoop(server)
}

func runLanguageServerLoop(server *languageServer) error {
	for {
		message, err := readLSPMessage(server.in)
		if errors.Is(err, io.EOF) {
			server.stopRequests()
			server.requestWG.Wait()
			return server.takeAsyncError()
		}
		if err != nil {
			server.stopRequests()
			server.requestWG.Wait()
			return err
		}
		var envelope lspEnvelope
		if json.Unmarshal(message, &envelope) == nil {
			if envelope.Method == "$/cancelRequest" {
				server.cancelRequest(envelope.Params)
				continue
			}
			if envelope.Method == "shutdown" {
				server.requestWG.Wait()
				if err := server.takeAsyncError(); err != nil {
					return err
				}
			}
			if envelope.IDPresent() && asynchronousLSPMethod(envelope.Method) {
				if err := server.dispatchRequest(message, envelope.ID); err != nil {
					return err
				}
				if err := server.takeAsyncError(); err != nil {
					return err
				}
				continue
			}
		}
		if err := server.handle(message); err != nil {
			server.stopRequests()
			server.requestWG.Wait()
			return err
		}
		if err := server.takeAsyncError(); err != nil {
			return err
		}
		if server.writeErr != nil {
			server.stopRequests()
			server.requestWG.Wait()
			return server.writeErr
		}
		if server.exited {
			server.stopRequests()
			server.requestWG.Wait()
			if err := server.takeAsyncError(); err != nil {
				return err
			}
			if !server.shutdown {
				return fmt.Errorf("received exit before shutdown")
			}
			return nil
		}
	}
}

func (message *lspEnvelope) IDPresent() bool {
	return len(message.ID) != 0 && !bytes.Equal(bytes.TrimSpace(message.ID), []byte("null"))
}

func asynchronousLSPMethod(method string) bool {
	switch method {
	case "textDocument/formatting", "textDocument/semanticTokens/full", "textDocument/definition", "textDocument/completion", "textDocument/hover", "textDocument/references", "textDocument/rename":
		return true
	default:
		return false
	}
}

func (s *languageServer) dispatchRequest(data []byte, id json.RawMessage) error {
	key := string(bytes.TrimSpace(id))
	s.requestMu.Lock()
	if s.stopping {
		s.requestMu.Unlock()
		return nil
	}
	if _, duplicate := s.requestCancels[key]; duplicate {
		s.requestMu.Unlock()
		return s.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32600, "message": "Duplicate request id"}})
	}
	if len(s.requestCancels) >= maxLSPInFlightRequests {
		s.requestMu.Unlock()
		return s.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32002, "message": "Server request limit reached"}})
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.requestCancels[key] = cancel
	s.requestWG.Add(1)
	s.requestMu.Unlock()

	requestServer := *s
	requestServer.documents = make(map[string]*lspDocument, len(s.documents))
	for uri, document := range s.documents {
		copyDocument := *document
		copyDocument.text = append([]byte(nil), document.text...)
		requestServer.documents[uri] = &copyDocument
	}
	requestServer.requestContext = ctx
	go func() {
		defer s.requestWG.Done()
		defer s.finishRequest(key)
		select {
		case s.requestSlots <- struct{}{}:
			defer func() { <-s.requestSlots }()
		case <-ctx.Done():
			s.writeCancelledRequest(id)
			return
		}
		if s.requestGate != nil {
			s.requestGate(ctx)
		}
		if ctx.Err() != nil {
			s.writeCancelledRequest(id)
			return
		}
		if err := requestServer.handle(data); err != nil {
			s.storeAsyncError(err)
		}
	}()
	return nil
}

func (s *languageServer) cancelRequest(params json.RawMessage) {
	var payload struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &payload) != nil || len(payload.ID) == 0 {
		return
	}
	key := string(bytes.TrimSpace(payload.ID))
	s.requestMu.Lock()
	cancel := s.requestCancels[key]
	s.requestMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *languageServer) finishRequest(key string) {
	s.requestMu.Lock()
	cancel := s.requestCancels[key]
	delete(s.requestCancels, key)
	s.requestMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *languageServer) stopRequests() {
	s.requestMu.Lock()
	s.stopping = true
	for _, cancel := range s.requestCancels {
		cancel()
	}
	s.requestMu.Unlock()
}

func (s *languageServer) isStopping() bool {
	if s.requestMu == nil {
		return false
	}
	s.requestMu.Lock()
	defer s.requestMu.Unlock()
	return s.stopping
}

func (s *languageServer) writeCancelledRequest(id json.RawMessage) {
	s.requestMu.Lock()
	stopping := s.stopping
	s.requestMu.Unlock()
	if !stopping {
		if err := s.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32800, "message": "Request cancelled"}}); err != nil {
			s.storeAsyncError(err)
		}
	}
}

func (s *languageServer) storeAsyncError(err error) {
	if s.asyncErrMu == nil {
		return
	}
	s.asyncErrMu.Lock()
	if s.asyncErr == nil {
		s.asyncErr = err
	}
	s.asyncErrMu.Unlock()
}

func (s *languageServer) takeAsyncError() error {
	if s.asyncErrMu == nil {
		return nil
	}
	s.asyncErrMu.Lock()
	defer s.asyncErrMu.Unlock()
	err := s.asyncErr
	s.asyncErr = nil
	return err
}

type lspEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (s *languageServer) handle(data []byte) error {
	var message lspEnvelope
	if err := json.Unmarshal(data, &message); err != nil {
		return s.write(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "Parse error"}})
	}
	if message.JSONRPC != "2.0" || message.Method == "" {
		if len(message.ID) != 0 {
			return s.write(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": map[string]any{"code": -32600, "message": "Invalid Request"}})
		}
		return nil
	}
	if s.requestContext != nil && s.requestContext.Err() != nil {
		if message.IDPresent() && !s.isStopping() {
			return s.write(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": map[string]any{"code": -32800, "message": "Request cancelled"}})
		}
		return nil
	}
	var result any
	var response bool
	var requestErr *lspError
	switch message.Method {
	case "initialize":
		response = true
		result = map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync":           map[string]any{"openClose": true, "change": 2},
				"completionProvider":         map[string]any{"resolveProvider": false},
				"hoverProvider":              true,
				"documentFormattingProvider": true,
				"definitionProvider":         true,
				"referencesProvider":         map[string]any{"workDoneProgress": false},
				"renameProvider":             true,
				"semanticTokensProvider": map[string]any{
					"legend": map[string]any{
						"tokenTypes":     []string{"namespace", "type", "class", "enum", "interface", "struct", "typeParameter", "parameter", "variable", "property", "enumMember", "function", "method", "keyword", "modifier", "comment", "string", "number", "operator"},
						"tokenModifiers": []string{},
					},
					"full": true,
				},
			},
			"serverInfo": map[string]any{"name": "vex", "version": version},
		}
	case "initialized":
	case "shutdown":
		s.shutdown = true
		response, result = true, nil
	case "exit":
		s.exited = true
	case "textDocument/didOpen":
		requestErr = s.didOpen(message.Params)
	case "textDocument/didChange":
		requestErr = s.didChange(message.Params)
	case "textDocument/didClose":
		requestErr = s.didClose(message.Params)
	case "textDocument/formatting":
		response = true
		result, requestErr = s.formatting(message.Params)
	case "textDocument/semanticTokens/full":
		response = true
		result, requestErr = s.semanticTokens(message.Params)
	case "textDocument/definition":
		response = true
		result, requestErr = s.definition(message.Params)
	case "textDocument/completion":
		response = true
		result, requestErr = s.completion(message.Params)
	case "textDocument/hover":
		response = true
		result, requestErr = s.hover(message.Params)
	case "textDocument/references":
		response = true
		result, requestErr = s.references(message.Params)
	case "textDocument/rename":
		response = true
		result, requestErr = s.rename(message.Params)
	default:
		if len(message.ID) != 0 {
			response = true
			requestErr = &lspError{code: -32601, message: "Method not found"}
		}
	}
	if s.requestContext != nil && s.requestContext.Err() != nil && message.IDPresent() {
		if s.isStopping() {
			return nil
		}
		requestErr = &lspError{code: -32800, message: "Request cancelled"}
		result = nil
	}
	if len(message.ID) == 0 || !response {
		return nil
	}
	if requestErr != nil {
		return s.write(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": map[string]any{"code": requestErr.code, "message": requestErr.message}})
	}
	return s.write(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": result})
}

type lspError struct {
	code    int
	message string
}

func (s *languageServer) didOpen(params json.RawMessage) *lspError {
	var payload struct {
		Document struct {
			URI        string `json:"uri"`
			LanguageID string `json:"languageId"`
			Version    int    `json:"version"`
			Text       string `json:"text"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return &lspError{-32602, "Invalid didOpen parameters"}
	}
	if _, err := filePathFromURI(payload.Document.URI); err != nil {
		return &lspError{-32602, "Document URI must be a file URI"}
	}
	if !s.fitsOpenDocumentBudget(payload.Document.URI, int64(len(payload.Document.Text))) {
		version := payload.Document.Version
		if previous := s.documents[payload.Document.URI]; previous != nil {
			version = previous.version
		}
		s.publishOpenDocumentLimit(payload.Document.URI, version)
		return nil
	}
	doc := &lspDocument{uri: payload.Document.URI, text: []byte(payload.Document.Text), version: payload.Document.Version}
	s.documents[doc.uri] = doc
	s.publishDiagnostics(doc)
	return nil
}

func (s *languageServer) didChange(params json.RawMessage) *lspError {
	var payload struct {
		Document struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
		} `json:"textDocument"`
		Changes []struct {
			Range *lspRange `json:"range"`
			Text  string    `json:"text"`
		} `json:"contentChanges"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return &lspError{-32602, "Invalid didChange parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil || payload.Document.Version <= doc.version {
		return nil
	}
	updatedText := append([]byte(nil), doc.text...)
	for _, change := range payload.Changes {
		if change.Range == nil {
			updatedText = []byte(change.Text)
			continue
		}
		if change.Range.Start.Line < 0 || change.Range.Start.Character < 0 || change.Range.End.Line < 0 || change.Range.End.Character < 0 {
			return &lspError{-32602, "Invalid change range"}
		}
		file := source.New(doc.uri, updatedText)
		start, end := byteOffsetAtUTF16(file, change.Range.Start), byteOffsetAtUTF16(file, change.Range.End)
		if start > end {
			return &lspError{-32602, "Invalid change range"}
		}
		updated := make([]byte, 0, len(updatedText)-(end-start)+len(change.Text))
		updated = append(updated, updatedText[:start]...)
		updated = append(updated, change.Text...)
		updated = append(updated, updatedText[end:]...)
		updatedText = updated
	}
	if !s.fitsOpenDocumentBudget(doc.uri, int64(len(updatedText))) {
		s.publishOpenDocumentLimit(doc.uri, doc.version)
		return nil
	}
	doc.text = updatedText
	doc.version = payload.Document.Version
	s.publishDiagnostics(doc)
	return nil
}

func (s *languageServer) fitsOpenDocumentBudget(uri string, candidateBytes int64) bool {
	limit := s.maxOpenDocumentBytes
	if limit <= 0 {
		limit = maxLSPOpenDocumentBytes
	}
	if candidateBytes < 0 || candidateBytes > limit {
		return false
	}
	documentLimit := s.maxOpenDocuments
	if documentLimit <= 0 {
		documentLimit = maxLSPOpenDocuments
	}
	if s.documents[uri] == nil && len(s.documents) >= documentLimit {
		return false
	}
	used := int64(0)
	for existingURI, document := range s.documents {
		if existingURI == uri {
			continue
		}
		size := int64(len(document.text))
		if size > limit-used {
			return false
		}
		used += size
	}
	return used <= limit-candidateBytes
}

func (s *languageServer) publishOpenDocumentLimit(uri string, version int) {
	diagnostic := lspDiagnostic{
		Range:    lspRange{},
		Severity: 1,
		Code:     "VX-LSP001",
		Source:   "vex",
		Message:  fmt.Sprintf("open document limit exceeded: maximum %d documents and %d MiB of source", maxLSPOpenDocuments, maxLSPOpenDocumentBytes>>20),
	}
	s.writeErr = s.write(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/publishDiagnostics",
		"params":  map[string]any{"uri": uri, "version": version, "diagnostics": []lspDiagnostic{diagnostic}},
	})
}

func (s *languageServer) didClose(params json.RawMessage) *lspError {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return &lspError{-32602, "Invalid didClose parameters"}
	}
	delete(s.documents, payload.Document.URI)
	closedPath, pathErr := filePathFromURI(payload.Document.URI)
	if pathErr == nil {
		openURIs := make([]string, 0, len(s.documents))
		for uri := range s.documents {
			openURIs = append(openURIs, uri)
		}
		sort.Strings(openURIs)
		for _, uri := range openURIs {
			openPath, openErr := filePathFromURI(uri)
			if openErr != nil {
				continue
			}
			analysis := s.analyzeDocument(s.documents[uri], openPath)
			if analysis.fileFor(closedPath) != nil {
				s.publishAnalysisDiagnostics(analysis)
				return nil
			}
		}
	}
	s.clearDiagnosticsURI(payload.Document.URI)
	return nil
}

func (s *languageServer) formatting(params json.RawMessage) ([]map[string]any, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return nil, &lspError{-32602, "Invalid formatting parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return []map[string]any{}, nil
	}
	file := source.New(doc.uri, doc.text)
	formatted, diagnostics := vexformat.Format(file)
	if len(diagnostics) != 0 || bytes.Equal(formatted, doc.text) {
		return []map[string]any{}, nil
	}
	end := positionAtUTF16(file, len(file.Text))
	return []map[string]any{{"range": lspRange{Start: lspPosition{}, End: end}, "newText": string(formatted)}}, nil
}

func (s *languageServer) semanticTokens(params json.RawMessage) (map[string]any, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return nil, &lspError{-32602, "Invalid semantic-token parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return map[string]any{"data": []int{}}, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	file, program, typed, _ := session.Frontend(path, doc.text)
	tokens, _ := lexer.Lex(file)
	semanticTypes := semanticTokenClassifications(tokens, program, typed)
	var absolute []absoluteSemanticToken
	for _, token := range tokens {
		if tokenType, ok := semanticTokenType(token.Kind); ok {
			if classified, exists := semanticTypes[token.Span.Start]; exists {
				tokenType = classified
			}
			absolute = append(absolute, semanticTokenSegments(file, token.Span, tokenType)...)
		}
		for _, trivia := range token.LeadingTrivia {
			if trivia.Kind == lexer.LineCommentTrivia || trivia.Kind == lexer.DocCommentTrivia || trivia.Kind == lexer.BlockCommentTrivia {
				absolute = append(absolute, semanticTokenSegments(file, trivia.Span, 15)...)
			}
		}
	}
	sort.Slice(absolute, func(i, j int) bool {
		if absolute[i].line != absolute[j].line {
			return absolute[i].line < absolute[j].line
		}
		return absolute[i].character < absolute[j].character
	})
	data := make([]int, 0, len(absolute)*5)
	previousLine, previousCharacter := 0, 0
	for _, token := range absolute {
		deltaLine := token.line - previousLine
		deltaCharacter := token.character
		if deltaLine == 0 {
			deltaCharacter -= previousCharacter
		}
		data = append(data, deltaLine, deltaCharacter, token.length, token.tokenType, 0)
		previousLine, previousCharacter = token.line, token.character
	}
	return map[string]any{"data": data}, nil
}

type lspLocation struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type lspTextEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type lspWorkspaceEdit struct {
	Changes map[string][]lspTextEdit `json:"changes"`
}

func (analysis *lspAnalysis) tokensFor(path string) []lexer.Token {
	return analysis.tokens[lspPathKey(path)]
}

func (analysis *lspAnalysis) fileFor(path string) *source.File {
	return analysis.files[lspPathKey(path)]
}

func (s *languageServer) analyzeDocument(doc *lspDocument, path string) *lspAnalysis {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return analyzeLSPFiles([]*source.File{source.New(path, doc.text)})
	}
	directory := filepath.Dir(absolutePath)
	if analysis, ok := s.analyzeImportedProjectOnDisk(absolutePath); ok {
		return analysis
	}
	openByPath := make(map[string][]byte)
	for _, open := range s.documents {
		openPath, pathErr := filePathFromURI(open.uri)
		if pathErr == nil && lspPathKey(filepath.Dir(openPath)) == lspPathKey(directory) {
			openByPath[lspPathKey(openPath)] = open.text
		}
	}
	openByPath[lspPathKey(absolutePath)] = doc.text

	entries, err := os.ReadDir(directory)
	if err != nil {
		return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
	}
	files := make([]*source.File, 0, len(entries))
	var totalBytes int64
	currentIncluded := false
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".vx" {
			continue
		}
		candidate := filepath.Join(directory, entry.Name())
		info, statErr := os.Lstat(candidate)
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if len(files) >= maxLSPModuleFiles {
			return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
		}
		var text []byte
		if openText, exists := openByPath[lspPathKey(candidate)]; exists {
			text = append([]byte(nil), openText...)
		} else {
			remaining := int64(maxLSPModuleBytes) - totalBytes
			if remaining < 0 || info.Size() > remaining {
				return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
			}
			file, openErr := os.Open(candidate)
			if openErr != nil {
				continue
			}
			text, err = io.ReadAll(io.LimitReader(file, remaining+1))
			closeErr := file.Close()
			if err != nil || closeErr != nil || int64(len(text)) > remaining {
				return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
			}
		}
		if int64(len(text)) > int64(maxLSPModuleBytes)-totalBytes {
			return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
		}
		totalBytes += int64(len(text))
		files = append(files, source.New(candidate, text))
		if lspPathKey(candidate) == lspPathKey(absolutePath) {
			currentIncluded = true
		}
	}
	if !currentIncluded {
		if len(files) >= maxLSPModuleFiles || int64(len(doc.text)) > int64(maxLSPModuleBytes)-totalBytes {
			return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
		}
		files = append(files, source.New(absolutePath, doc.text))
	}
	analysis := analyzeLSPFiles(files)
	for _, diagnostic := range analysis.diagnostics {
		if diagnostic.Code == "VX-MOD002" {
			return analyzeLSPFiles([]*source.File{source.New(absolutePath, doc.text)})
		}
	}
	return analysis
}

// analyzeImportedProjectOnDisk analyzes the resolved local import graph,
// overlaying open buffers while retaining disk contents for unopened files.
func (s *languageServer) analyzeImportedProjectOnDisk(path string) (*lspAnalysis, bool) {
	rootPaths := []string{path}
	if entry, root, err := resolveProjectSource(path); err == nil && root != "" {
		rootPaths = append(rootPaths, entry)
	}
	openURIs := make([]string, 0, len(s.documents))
	for uri := range s.documents {
		openURIs = append(openURIs, uri)
	}
	sort.Strings(openURIs)
	if len(openURIs) > maxLSPProjectRootCandidates {
		openURIs = openURIs[:maxLSPProjectRootCandidates]
	}
	for _, uri := range openURIs {
		openPath, err := filePathFromURI(uri)
		if err != nil {
			continue
		}
		rootPaths = append(rootPaths, openPath)
		if entry, root, err := resolveProjectSource(openPath); err == nil && root != "" {
			rootPaths = append(rootPaths, entry)
		}
	}
	seenRoots := make(map[string]bool, len(rootPaths))
	var best *lspAnalysis
	for _, rootPath := range rootPaths {
		key := lspPathKey(rootPath)
		if seenRoots[key] {
			continue
		}
		seenRoots[key] = true
		if analysis, ok := s.analyzeProjectRootOnDisk(rootPath, path); ok && (best == nil || len(analysis.files) > len(best.files)) {
			best = analysis
		}
	}
	return best, best != nil
}

func (s *languageServer) analyzeProjectRootOnDisk(rootPath, requiredPath string) (*lspAnalysis, bool) {
	overlays := make(map[string][]byte, len(s.documents))
	for _, open := range s.documents {
		openPath, err := filePathFromURI(open.uri)
		if err == nil {
			overlays[openPath] = open.text
		}
	}
	project, loadDiagnostics := session.LoadProjectWithOverlays(rootPath, overlays)
	if project == nil || len(loadDiagnostics) != 0 || project.Files == nil {
		return nil, false
	}
	files := project.Files.Files()
	if len(files) == 0 {
		return nil, false
	}
	byPath := make(map[string]*source.File, len(files))
	rootIncluded := false
	requiredIncluded := false
	for _, file := range files {
		key := lspPathKey(file.Name)
		byPath[key] = file
		if key == lspPathKey(rootPath) {
			rootIncluded = true
		}
		if key == lspPathKey(requiredPath) {
			requiredIncluded = true
		}
	}
	if !rootIncluded || !requiredIncluded {
		return nil, false
	}
	// Same-directory analysis also includes sibling source files even when
	// they are not imported. Keep that behavior by declining project analysis
	// whenever any loaded module directory has such an unrepresented sibling.
	checkedDirectories := make(map[string]bool)
	for _, file := range files {
		directory := filepath.Dir(file.Name)
		directoryKey := lspPathKey(directory)
		if checkedDirectories[directoryKey] {
			continue
		}
		checkedDirectories[directoryKey] = true
		entries, err := os.ReadDir(directory)
		if err != nil {
			return nil, false
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".vx" {
				continue
			}
			candidate := filepath.Join(directory, entry.Name())
			info, err := os.Lstat(candidate)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				continue
			}
			if byPath[lspPathKey(candidate)] == nil {
				return nil, false
			}
		}
	}
	program, typed, diagnostics := session.FrontendProject(project)
	analysis := &lspAnalysis{
		files:       byPath,
		tokens:      make(map[string][]lexer.Token, len(files)),
		program:     program,
		typed:       typed,
		diagnostics: diagnostics,
		projectRoot: rootPath,
	}
	for _, file := range files {
		tokens, _ := lexer.Lex(file)
		analysis.tokens[lspPathKey(file.Name)] = tokens
	}
	return analysis, true
}

func analyzeLSPProjectRoot(rootPath string, overlays map[string][]byte) (*lspAnalysis, bool) {
	project, loadDiagnostics := session.LoadProjectWithOverlays(rootPath, overlays)
	if project == nil || len(loadDiagnostics) != 0 || project.Files == nil {
		return nil, false
	}
	files := project.Files.Files()
	program, typed, diagnostics := session.FrontendProject(project)
	analysis := &lspAnalysis{
		files:       make(map[string]*source.File, len(files)),
		tokens:      make(map[string][]lexer.Token, len(files)),
		program:     program,
		typed:       typed,
		diagnostics: diagnostics,
		projectRoot: rootPath,
	}
	for _, file := range files {
		key := lspPathKey(file.Name)
		analysis.files[key] = file
		tokens, _ := lexer.Lex(file)
		analysis.tokens[key] = tokens
	}
	return analysis, true
}

func analyzeLSPFiles(files []*source.File) *lspAnalysis {
	program, typed, diagnostics := session.FrontendFiles(files)
	analysis := &lspAnalysis{files: make(map[string]*source.File, len(files)), tokens: make(map[string][]lexer.Token, len(files)), program: program, typed: typed, diagnostics: diagnostics}
	for _, file := range files {
		key := lspPathKey(file.Name)
		analysis.files[key] = file
		tokens, _ := lexer.Lex(file)
		analysis.tokens[key] = tokens
	}
	return analysis
}

func lspPathKey(path string) string {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func fileURIForPath(path string) string {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	uriPath := filepath.ToSlash(path)
	if runtime.GOOS == "windows" && len(uriPath) >= 2 && uriPath[1] == ':' {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath}).String()
}

func (s *languageServer) documentURI(path string) string {
	key := lspPathKey(path)
	for _, document := range s.documents {
		documentPath, err := filePathFromURI(document.uri)
		if err == nil && lspPathKey(documentPath) == key {
			return document.uri
		}
	}
	return fileURIForPath(path)
}

// completion provides declaration and lexically visible local-name suggestions
// from the current document, including when the final expression is incomplete.
func (s *languageServer) completion(params json.RawMessage) ([]map[string]any, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position lspPosition `json:"position"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" || payload.Position.Line < 0 || payload.Position.Character < 0 {
		return nil, &lspError{-32602, "Invalid completion parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return []map[string]any{}, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	file := source.New(path, doc.text)
	offset := byteOffsetAtUTF16(file, payload.Position)
	if offset < 0 || offset > len(doc.text) || strings.Count(string(doc.text), "\n") < payload.Position.Line {
		return []map[string]any{}, nil
	}
	lineStart := offset
	for lineStart > 0 && doc.text[lineStart-1] != '\n' && doc.text[lineStart-1] != '\r' {
		lineStart--
	}
	prefixStart := offset
	for prefixStart > lineStart && isLSPIdentifierByte(doc.text[prefixStart-1]) {
		prefixStart--
	}
	prefix := string(doc.text[prefixStart:offset])
	tokens, _ := lexer.Lex(file)
	_, program, typed, _ := session.Frontend(path, doc.text)
	seen := make(map[string]bool)
	var labels []string
	add := func(name string) {
		if name != "" && strings.HasPrefix(name, prefix) && !seen[name] {
			seen[name] = true
			labels = append(labels, name)
		}
	}
	if program != nil {
		for _, declaration := range program.Declarations {
			switch node := declaration.(type) {
			case *parser.Function:
				add(node.Name)
			case *parser.Constant:
				add(node.Name)
			case *parser.TypeAlias:
				add(node.Name)
			case *parser.StructDecl:
				add(node.Name)
			case *parser.EnumDecl:
				add(node.Name)
			case *parser.InterfaceDecl:
				add(node.Name)
			}
		}
		if function := functionAt(program, offset); function != nil {
			for _, parameter := range function.Parameters {
				add(parameter.Name)
			}
			collectVisibleLocals(function.Body, offset, add, typed)
		}
	} else {
		// Parser recovery may fail to produce a program for a severely broken
		// buffer. Keep useful declarations from the lexical prefix in that case.
		declKeywords := map[string]bool{"fn": true, "let": true, "var": true, "const": true, "type": true, "struct": true, "enum": true, "interface": true}
		for i := 0; i+1 < len(tokens); i++ {
			if declKeywords[tokens[i].Text] && tokens[i+1].Kind == lexer.Identifier {
				add(tokens[i+1].Text)
			}
		}
	}
	sort.Strings(labels)
	items := make([]map[string]any, 0, len(labels))
	for _, label := range labels {
		items = append(items, map[string]any{"label": label, "kind": 6})
	}
	return items, nil
}

func functionAt(program *parser.Program, offset int) *parser.Function {
	for _, declaration := range program.Declarations {
		if function, ok := declaration.(*parser.Function); ok && function.Body != nil {
			span := function.Body.SourceSpan()
			if span.Start <= offset && offset <= span.End {
				return function
			}
		}
	}
	return nil
}

func collectVisibleLocals(statement parser.Stmt, offset int, add func(string), typed *sema.Result) {
	switch node := statement.(type) {
	case *parser.BlockStmt:
		if offset < node.Span.Start || offset > node.Span.End {
			return
		}
		for _, child := range node.Statements {
			if child.SourceSpan().Start > offset {
				break
			}
			switch local := child.(type) {
			case *parser.BlockStmt:
				if local.Span.Start <= offset && offset <= local.Span.End {
					collectVisibleLocals(local, offset, add, typed)
				}
			case *parser.LetStmt:
				if local.Span.End <= offset {
					for _, binding := range parser.BindingNames(local.Pattern) {
						add(binding.Name)
					}
					if local.Pattern == nil {
						add(local.Name)
					}
				}
				collectVisibleExpression(local.Value, offset, add, typed)
			case *parser.ReturnStmt:
				collectVisibleExpression(local.Value, offset, add, typed)
			case *parser.ExprStmt:
				collectVisibleExpression(local.Value, offset, add, typed)
			case *parser.DeferStmt:
				collectVisibleExpression(local.Call, offset, add, typed)
			case *parser.AssignStmt:
				collectVisibleExpression(local.Target, offset, add, typed)
				collectVisibleExpression(local.Value, offset, add, typed)
			case *parser.IfStmt:
				collectVisibleExpression(local.Condition, offset, add, typed)
				if local.Then != nil && local.Then.Span.Start <= offset && offset <= local.Then.Span.End {
					collectVisibleLocals(local.Then, offset, add, typed)
				} else if local.Else != nil && local.Else.SourceSpan().Start <= offset && offset <= local.Else.SourceSpan().End {
					collectVisibleLocals(local.Else, offset, add, typed)
				}
			case *parser.WhileStmt:
				collectVisibleExpression(local.Condition, offset, add, typed)
				if local.Body != nil && local.Body.Span.Start <= offset && offset <= local.Body.Span.End {
					collectVisibleLocals(local.Body, offset, add, typed)
				}
			case *parser.LoopStmt:
				if local.Body != nil && local.Body.Span.Start <= offset && offset <= local.Body.Span.End {
					collectVisibleLocals(local.Body, offset, add, typed)
				}
			case *parser.ForRangeStmt:
				collectVisibleExpression(local.Start, offset, add, typed)
				collectVisibleExpression(local.End, offset, add, typed)
				if local.Body != nil && local.Body.Span.Start <= offset && offset <= local.Body.Span.End {
					add(local.Name)
					collectVisibleLocals(local.Body, offset, add, typed)
				}
			case *parser.ForEachStmt:
				collectVisibleExpression(local.Iterable, offset, add, typed)
				if local.Body != nil && local.Body.Span.Start <= offset && offset <= local.Body.Span.End {
					add(local.Name)
					collectVisibleLocals(local.Body, offset, add, typed)
				}
			case *parser.MatchStmt:
				collectVisibleExpression(local.Value, offset, add, typed)
				for _, arm := range local.Arms {
					if arm.Guard != nil && spanContains(arm.Guard.SourceSpan(), offset) {
						collectPatternBindings(arm.Pattern, lspPatternVariantNames(typed, local.Value), add)
						collectVisibleExpression(arm.Guard, offset, add, typed)
					}
					if arm.Body != nil && spanContains(arm.Body.Span, offset) {
						collectPatternBindings(arm.Pattern, lspPatternVariantNames(typed, local.Value), add)
						collectVisibleLocals(arm.Body, offset, add, typed)
					}
				}
			}
		}
	}
}

func collectVisibleExpression(expression parser.Expr, offset int, add func(string), typed *sema.Result) {
	if expression == nil || !spanContains(expression.SourceSpan(), offset) {
		return
	}
	switch node := expression.(type) {
	case *parser.TupleExpr:
		for _, element := range node.Elements {
			collectVisibleExpression(element, offset, add, typed)
		}
	case *parser.ArrayExpr:
		for _, element := range node.Elements {
			collectVisibleExpression(element, offset, add, typed)
		}
	case *parser.UnaryExpr:
		collectVisibleExpression(node.Operand, offset, add, typed)
	case *parser.BinaryExpr:
		collectVisibleExpression(node.Left, offset, add, typed)
		collectVisibleExpression(node.Right, offset, add, typed)
	case *parser.CallExpr:
		collectVisibleExpression(node.Callee, offset, add, typed)
		for _, argument := range node.Arguments {
			collectVisibleExpression(argument, offset, add, typed)
		}
	case *parser.FieldExpr:
		collectVisibleExpression(node.Object, offset, add, typed)
	case *parser.IndexExpr:
		collectVisibleExpression(node.Object, offset, add, typed)
		collectVisibleExpression(node.Index, offset, add, typed)
	case *parser.SliceExpr:
		collectVisibleExpression(node.Object, offset, add, typed)
		collectVisibleExpression(node.Start, offset, add, typed)
		collectVisibleExpression(node.End, offset, add, typed)
	case *parser.StructLiteralExpr:
		for _, field := range node.Fields {
			collectVisibleExpression(field.Value, offset, add, typed)
		}
	case *parser.PropagateExpr:
		collectVisibleExpression(node.Value, offset, add, typed)
	case *parser.CastExpr:
		collectVisibleExpression(node.Value, offset, add, typed)
	case *parser.InterpolatedStringExpr:
		for _, segment := range node.Segments {
			collectVisibleExpression(segment.Value, offset, add, typed)
		}
	case *parser.IfExpr:
		collectVisibleExpression(node.Condition, offset, add, typed)
		collectVisibleBlockExpression(node.Then, offset, add, typed)
		collectVisibleBlockExpression(node.Else, offset, add, typed)
	case *parser.MatchExpr:
		collectVisibleExpression(node.Value, offset, add, typed)
		for _, arm := range node.Arms {
			if arm.Guard != nil && spanContains(arm.Guard.SourceSpan(), offset) {
				collectPatternBindings(arm.Pattern, lspPatternVariantNames(typed, node.Value), add)
				collectVisibleExpression(arm.Guard, offset, add, typed)
			}
			if arm.Value != nil && spanContains(arm.Value.SourceSpan(), offset) {
				collectPatternBindings(arm.Pattern, lspPatternVariantNames(typed, node.Value), add)
				collectVisibleExpression(arm.Value, offset, add, typed)
			}
		}
	case *parser.BlockExpr:
		collectVisibleLocals(&parser.BlockStmt{Statements: node.Statements, Span: node.Span}, offset, add, typed)
		collectVisibleExpression(node.Value, offset, add, typed)
	case *parser.ClosureExpr:
		if node.Body != nil && spanContains(node.Body.Span, offset) {
			for _, parameter := range node.Parameters {
				add(parameter.Name)
			}
			collectVisibleLocals(node.Body, offset, add, typed)
		}
	}
}

func collectVisibleBlockExpression(block *parser.BlockExpr, offset int, add func(string), typed *sema.Result) {
	if block != nil && spanContains(block.Span, offset) {
		collectVisibleExpression(block, offset, add, typed)
	}
}

func spanContains(span source.Span, offset int) bool {
	return span.Start <= offset && offset <= span.End
}

func lspPatternVariantNames(typed *sema.Result, scrutinee parser.Expr) map[string]bool {
	variants := make(map[string]bool)
	if typed == nil {
		// On parser recovery, keep plausible binding names rather than hiding
		// them based on unrelated enums elsewhere in the document.
		return variants
	}
	typ, exists := typed.ExprTypes[scrutinee]
	if !exists {
		return variants
	}
	enumName := typ.Name
	if genericStart := strings.IndexByte(enumName, '<'); genericStart >= 0 {
		enumName = enumName[:genericStart]
	}
	if enumName == "Option" {
		variants["Some"], variants["None"] = true, true
	}
	if enumName == "Result" {
		variants["Ok"], variants["Err"] = true, true
	}
	if enumeration := typed.Enums[enumName]; enumeration != nil {
		for _, variant := range enumeration.Variants {
			variants[variant.Name] = true
		}
	}
	return variants
}

func collectPatternBindings(pattern parser.Expr, variants map[string]bool, add func(string)) {
	switch node := pattern.(type) {
	case *parser.NameExpr:
		if node.Name != "_" && !variants[node.Name] {
			add(node.Name)
		}
	case *parser.TupleExpr:
		for _, element := range node.Elements {
			collectPatternBindings(element, variants, add)
		}
	case *parser.CallExpr:
		for _, argument := range node.Arguments {
			collectPatternBindings(argument, variants, add)
		}
	case *parser.StructLiteralExpr:
		for _, field := range node.Fields {
			collectPatternBindings(field.Value, variants, add)
		}
	}
}

func isLSPIdentifierByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func (s *languageServer) hover(params json.RawMessage) (map[string]any, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position lspPosition `json:"position"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" || payload.Position.Line < 0 || payload.Position.Character < 0 {
		return nil, &lspError{-32602, "Invalid hover parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return nil, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	file, program, typed, _ := session.Frontend(path, doc.text)
	if typed == nil || program == nil {
		return nil, nil
	}
	offset := byteOffsetAtUTF16(file, payload.Position)
	if offset < 0 || offset >= len(doc.text) || strings.Count(string(doc.text), "\n") < payload.Position.Line {
		return nil, nil
	}
	tokens, _ := lexer.Lex(file)
	var selected *lexer.Token
	for index := range tokens {
		token := &tokens[index]
		if token.Kind == lexer.Identifier && token.Span.Start <= offset && offset < token.Span.End {
			selected = token
			break
		}
	}
	if selected == nil {
		return nil, nil
	}
	label := ""
	if declarationKeywordBefore(tokens, selected) {
		if typ := localDeclarationHover(program, selected, typed); typ != "" {
			label = selected.Text + ": " + typ
		}
	}
	var best parser.Expr
	bestLength := int(^uint(0) >> 1)
	for expression, typ := range typed.ExprTypes {
		span := expression.SourceSpan()
		if span.Start <= offset && offset < span.End && span.End-span.Start < bestLength {
			best, bestLength = expression, span.End-span.Start
			label = selected.Text + ": " + typ.Name
		}
	}
	if name, ok := best.(*parser.NameExpr); ok {
		if symbol := typed.FunctionValues[name]; symbol != "" {
			if function, exists := typed.Functions[symbol]; exists {
				label = functionHover(symbol, function)
			}
		}
	}
	if label == "" {
		if function, exists := typed.Functions[selected.Text]; exists {
			label = functionHover(selected.Text, function)
		} else if structure := typed.Structs[selected.Text]; structure != nil {
			label = "struct " + structure.Name
		} else if enumeration := typed.Enums[selected.Text]; enumeration != nil {
			label = "enum " + enumeration.Name
		} else if iface := typed.Interfaces[selected.Text]; iface != nil {
			label = "interface " + iface.Name
		}
	}
	if label == "" {
		return nil, nil
	}
	span := selected.Span
	return map[string]any{
		"contents": map[string]any{"kind": "markdown", "value": "```vex\n" + label + "\n```"},
		"range":    lspRange{Start: positionAtUTF16(file, span.Start), End: positionAtUTF16(file, span.End)},
	}, nil
}

func declarationKeywordBefore(tokens []lexer.Token, selected *lexer.Token) bool {
	for index := range tokens {
		if &tokens[index] != selected || index == 0 {
			continue
		}
		previous := tokens[index-1].Text
		return previous == "let" || previous == "var"
	}
	return false
}

func localDeclarationHover(program *parser.Program, selected *lexer.Token, typed *sema.Result) string {
	var find func(parser.Stmt) string
	find = func(statement parser.Stmt) string {
		switch node := statement.(type) {
		case *parser.BlockStmt:
			for _, child := range node.Statements {
				if result := find(child); result != "" {
					return result
				}
			}
		case *parser.LetStmt:
			if node.Span.Start+4 > selected.Span.Start {
				return ""
			}
			var binding *parser.NameExpr
			for _, candidate := range parser.BindingNames(node.Pattern) {
				if candidate.Name == selected.Text && candidate.Span == selected.Span {
					binding = candidate
					break
				}
			}
			if node.Pattern == nil && node.Name == selected.Text {
				if node.Type != "" {
					return node.Type
				}
				if typ, ok := typed.ExprTypes[node.Value]; ok {
					return typ.Name
				}
			}
			if binding != nil {
				if typ, ok := typed.ExprTypes[binding]; ok {
					return typ.Name
				}
			}
			if node.Type != "" && node.Name == selected.Text {
				return node.Type
			}
			if typ, ok := typed.ExprTypes[node.Value]; ok && node.Name == selected.Text {
				return typ.Name
			}
		case *parser.IfStmt:
			if result := find(node.Then); result != "" {
				return result
			}
			return find(node.Else)
		case *parser.WhileStmt:
			return find(node.Body)
		case *parser.LoopStmt:
			return find(node.Body)
		case *parser.ForRangeStmt:
			return find(node.Body)
		case *parser.ForEachStmt:
			return find(node.Body)
		case *parser.MatchStmt:
			for _, arm := range node.Arms {
				if result := find(arm.Body); result != "" {
					return result
				}
			}
		}
		return ""
	}
	for _, item := range program.Declarations {
		if function, ok := item.(*parser.Function); ok && function.Body != nil {
			if typ := find(function.Body); typ != "" {
				return typ
			}
		}
	}
	return ""
}

func functionHover(name string, function sema.FunctionType) string {
	parameters := make([]string, 0, len(function.Parameters))
	if function.Declaration != nil {
		for _, parameter := range function.Declaration.Parameters {
			parameters = append(parameters, parameter.Name+": "+parameter.Type)
		}
	} else {
		for index, parameter := range function.Parameters {
			parameters = append(parameters, fmt.Sprintf("arg%d: %s", index, parameter.Name))
		}
	}
	result := function.Result.Name
	if result == "" {
		result = "void"
	}
	return "fn " + name + "(" + strings.Join(parameters, ", ") + ") -> " + result
}

func (s *languageServer) definition(params json.RawMessage) ([]lspLocation, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position lspPosition `json:"position"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return nil, &lspError{-32602, "Invalid definition parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return []lspLocation{}, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	analysis := s.analyzeDocument(doc, path)
	file := analysis.fileFor(path)
	if file == nil {
		return []lspLocation{}, nil
	}
	tokens := analysis.tokensFor(path)
	offset := byteOffsetAtUTF16(file, payload.Position)
	var selected *lexer.Token
	for index := range tokens {
		token := &tokens[index]
		if token.Kind == lexer.Identifier && token.Span.Start <= offset && offset < token.Span.End {
			selected = token
			break
		}
	}
	if selected == nil {
		return []lspLocation{}, nil
	}
	definition, ok := findDefinitionSpan(analysis, selected.Span, selected.Text)
	if !ok {
		return []lspLocation{}, nil
	}
	definitionFile := analysis.fileFor(definition.File)
	if definitionFile == nil {
		return []lspLocation{}, nil
	}
	return []lspLocation{{URI: s.documentURI(definition.File), Range: lspRange{Start: positionAtUTF16(definitionFile, definition.Start), End: positionAtUTF16(definitionFile, definition.End)}}}, nil
}

func (s *languageServer) references(params json.RawMessage) ([]lspLocation, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position lspPosition `json:"position"`
		Context  struct {
			IncludeDeclaration bool `json:"includeDeclaration"`
		} `json:"context"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" {
		return nil, &lspError{-32602, "Invalid references parameters"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return []lspLocation{}, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	analysis := s.analyzeDocument(doc, path)
	file := analysis.fileFor(path)
	if file == nil {
		return []lspLocation{}, nil
	}
	tokens := analysis.tokensFor(path)
	offset := byteOffsetAtUTF16(file, payload.Position)
	var selected *lexer.Token
	for index := range tokens {
		token := &tokens[index]
		if token.Kind == lexer.Identifier && token.Span.Start <= offset && offset < token.Span.End {
			selected = token
			break
		}
	}
	if selected == nil {
		return []lspLocation{}, nil
	}
	target, ok := findDefinitionSpan(analysis, selected.Span, selected.Text)
	if !ok && analysis.typed != nil {
		// Local declaration spans cover their `let` or parameter syntax. Match
		// only when the cursor token is the binding name inside that span.
		for reference, targetSpan := range analysis.typed.NameTargets {
			if reference.Span.File == selected.Span.File && targetSpan.File == selected.Span.File && targetSpan.Start <= selected.Span.Start && selected.Span.End <= targetSpan.End {
				if declaration, found := findNamedToken(tokens, targetSpan, selected.Text, false); found && declaration == selected.Span {
					target, ok = declaration, true
					break
				}
			}
		}
	}
	if !ok {
		return []lspLocation{}, nil
	}
	locations := make([]lspLocation, 0)
	seen := make(map[source.Span]bool)
	files := make([]*source.File, 0, len(analysis.files))
	for _, referenceFile := range analysis.files {
		files = append(files, referenceFile)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, referenceFile := range files {
		fileTokens := analysis.tokensFor(referenceFile.Name)
		for _, token := range fileTokens {
			if token.Kind != lexer.Identifier {
				continue
			}
			definition, resolved := findDefinitionSpan(analysis, token.Span, token.Text)
			if !resolved && analysis.typed != nil {
				for reference, targetSpan := range analysis.typed.NameTargets {
					if reference.Span.File == token.Span.File && targetSpan.File == token.Span.File && targetSpan.Start <= token.Span.Start && token.Span.End <= targetSpan.End {
						if declaration, found := findNamedToken(fileTokens, targetSpan, token.Text, false); found && declaration == token.Span {
							definition, resolved = declaration, true
							break
						}
					}
				}
			}
			if !resolved || definition != target || (!payload.Context.IncludeDeclaration && token.Span == target) || seen[token.Span] {
				continue
			}
			seen[token.Span] = true
			locations = append(locations, lspLocation{URI: s.documentURI(referenceFile.Name), Range: lspRange{Start: positionAtUTF16(referenceFile, token.Span.Start), End: positionAtUTF16(referenceFile, token.Span.End)}})
		}
	}
	return locations, nil
}

func (s *languageServer) rename(params json.RawMessage) (*lspWorkspaceEdit, *lspError) {
	var payload struct {
		Document struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position lspPosition `json:"position"`
		NewName  string      `json:"newName"`
	}
	if json.Unmarshal(params, &payload) != nil || payload.Document.URI == "" || payload.Position.Line < 0 || payload.Position.Character < 0 {
		return nil, &lspError{-32602, "Invalid rename parameters"}
	}
	if !validLSPIdentifier(payload.NewName) {
		return nil, &lspError{-32602, "New name must be a non-keyword identifier"}
	}
	doc := s.documents[payload.Document.URI]
	if doc == nil {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return nil, &lspError{-32602, "Document URI must be a file URI"}
	}
	analysis := s.analyzeDocument(doc, path)
	if analysis.typed == nil || session.HasErrors(analysis.diagnostics) {
		return nil, &lspError{-32602, "Cannot rename while the module has compile errors"}
	}
	file := analysis.fileFor(path)
	if file == nil {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	tokens := analysis.tokensFor(path)
	offset := byteOffsetAtUTF16(file, payload.Position)
	var selected *lexer.Token
	for index := range tokens {
		token := &tokens[index]
		if token.Kind == lexer.Identifier && token.Span.Start <= offset && offset < token.Span.End {
			selected = token
			break
		}
	}
	if selected == nil {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	if selected.Text == payload.NewName {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	target, resolved := findDefinitionSpan(analysis, selected.Span, selected.Text)
	if !resolved {
		for reference, targetSpan := range analysis.typed.NameTargets {
			if reference.Span.File == selected.Span.File && targetSpan.File == selected.Span.File && targetSpan.Start <= selected.Span.Start && selected.Span.End <= targetSpan.End {
				if declaration, found := findNamedToken(tokens, targetSpan, selected.Text, false); found && declaration == selected.Span {
					target, resolved = declaration, true
					break
				}
			}
		}
	}
	if !resolved {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	referenceParams, _ := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": payload.Document.URI},
		"position":     payload.Position,
		"context":      map[string]any{"includeDeclaration": true},
	})
	locations, problem := s.references(referenceParams)
	if problem != nil {
		return nil, problem
	}
	if len(locations) == 0 {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	type renameSite struct {
		uri, key string
		file     *source.File
		span     source.Span
		range_   lspRange
		start    int
		end      int
	}
	sites := make([]renameSite, 0, len(locations))
	seen := make(map[source.Span]bool, len(locations))
	for _, location := range locations {
		locationPath, pathErr := filePathFromURI(location.URI)
		if pathErr != nil {
			return nil, &lspError{-32602, "Rename target is outside the local workspace"}
		}
		referenceFile := analysis.fileFor(locationPath)
		if referenceFile == nil {
			return nil, &lspError{-32602, "Rename target is outside the analyzed module"}
		}
		start := byteOffsetAtUTF16(referenceFile, location.Range.Start)
		end := byteOffsetAtUTF16(referenceFile, location.Range.End)
		span := referenceFile.Span(start, end)
		if seen[span] || start < 0 || end < start || end > len(referenceFile.Text) || string(referenceFile.Text[start:end]) != selected.Text {
			continue
		}
		seen[span] = true
		sites = append(sites, renameSite{uri: location.URI, key: lspPathKey(referenceFile.Name), file: referenceFile, span: span, range_: location.Range, start: start, end: end})
	}
	if len(sites) == 0 {
		return &lspWorkspaceEdit{Changes: map[string][]lspTextEdit{}}, nil
	}
	var newTarget source.Span
	for _, site := range sites {
		if site.span == target {
			delta := 0
			for _, prior := range sites {
				if prior.key == site.key && prior.start < site.start {
					delta += len(payload.NewName) - (prior.end - prior.start)
				}
			}
			start := site.start + delta
			newTarget = site.file.Span(start, start+len(payload.NewName))
			break
		}
	}
	if newTarget.File == "" {
		return nil, &lspError{-32602, "Could not locate the symbol declaration for rename"}
	}
	byFile := make(map[string][]renameSite)
	for _, site := range sites {
		byFile[site.key] = append(byFile[site.key], site)
	}
	updatedFiles := make([]*source.File, 0, len(analysis.files))
	files := make([]*source.File, 0, len(analysis.files))
	for _, moduleFile := range analysis.files {
		files = append(files, moduleFile)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, moduleFile := range files {
		updated := append([]byte(nil), moduleFile.Text...)
		fileSites := byFile[lspPathKey(moduleFile.Name)]
		sort.Slice(fileSites, func(i, j int) bool { return fileSites[i].start > fileSites[j].start })
		for _, site := range fileSites {
			next := make([]byte, 0, len(updated)+(len(payload.NewName)-(site.end-site.start)))
			next = append(next, updated[:site.start]...)
			next = append(next, payload.NewName...)
			next = append(next, updated[site.end:]...)
			updated = next
		}
		updatedFiles = append(updatedFiles, source.New(moduleFile.Name, updated))
	}
	var validated *lspAnalysis
	if analysis.projectRoot != "" {
		overlays := make(map[string][]byte, len(updatedFiles))
		for _, updated := range updatedFiles {
			overlays[updated.Name] = updated.Text
		}
		var ok bool
		validated, ok = analyzeLSPProjectRoot(analysis.projectRoot, overlays)
		if !ok {
			return nil, &lspError{-32602, "Rename could not reload the analyzed module graph"}
		}
	} else {
		validated = analyzeLSPFiles(updatedFiles)
	}
	if validated.typed == nil || session.HasErrors(validated.diagnostics) {
		return nil, &lspError{-32602, "Rename would make the module invalid"}
	}
	for _, site := range sites {
		delta := 0
		for _, prior := range sites {
			if prior.key == site.key && prior.start < site.start {
				delta += len(payload.NewName) - (prior.end - prior.start)
			}
		}
		updatedSpan := site.file.Span(site.start+delta, site.start+delta+len(payload.NewName))
		if updatedSpan == newTarget {
			continue
		}
		resolvedTarget, ok := findDefinitionSpan(validated, updatedSpan, payload.NewName)
		if !ok || resolvedTarget != newTarget {
			return nil, &lspError{-32602, "Rename would change symbol resolution"}
		}
	}
	changes := make(map[string][]lspTextEdit)
	for _, site := range sites {
		changes[site.uri] = append(changes[site.uri], lspTextEdit{Range: site.range_, NewText: payload.NewName})
	}
	return &lspWorkspaceEdit{Changes: changes}, nil
}

func validLSPIdentifier(name string) bool {
	if name == "" || name == "_" || strings.HasPrefix(name, "__") {
		return false
	}
	tokens, diagnostics := lexer.Lex(source.New("rename.vx", []byte(name)))
	return len(diagnostics) == 0 && len(tokens) == 2 && tokens[0].Kind == lexer.Identifier && tokens[0].Text == name && tokens[1].Kind == lexer.EOF
}

func findDefinitionSpan(analysis *lspAnalysis, reference source.Span, name string) (source.Span, bool) {
	program, typed := analysis.program, analysis.typed
	if typed != nil {
		for referenceExpr, target := range typed.NameTargets {
			if referenceExpr.Span.Start == reference.Start && referenceExpr.Span.File == reference.File {
				return findNamedToken(analysis.tokensFor(target.File), target, name, false)
			}
		}
		for referenceExpr, functionName := range typed.FunctionValues {
			if referenceExpr.Span.File == reference.File && lastIdentifierTokenMatches(analysis.tokensFor(reference.File), referenceExpr.Span, reference, name) {
				if function, ok := typed.Functions[functionName]; ok && function.Declaration != nil {
					return functionNameToken(analysis.tokensFor(function.Declaration.Span.File), function.Declaration.Span)
				}
			}
		}
		for call, functionName := range typed.CallTargets {
			if callee, ok := call.Callee.(*parser.NameExpr); ok && callee.Span.File == reference.File && lastIdentifierTokenMatches(analysis.tokensFor(reference.File), callee.Span, reference, name) {
				if function, exists := typed.Functions[functionName]; exists && function.Declaration != nil {
					return functionNameToken(analysis.tokensFor(function.Declaration.Span.File), function.Declaration.Span)
				}
			}
		}
		for call, method := range typed.MethodCalls {
			field, ok := call.Callee.(*parser.FieldExpr)
			if !ok {
				continue
			}
			fieldName, found := lastNamedToken(analysis.tokensFor(field.Span.File), field.Span, field.Name)
			if !found || fieldName.Start != reference.Start || field.Span.File != reference.File {
				continue
			}
			if function, exists := typed.Methods[method.MethodKey]; exists && function.Declaration != nil {
				return declarationNameToken(analysis.tokensFor(function.Declaration.Span.File), function.Declaration.Span, lexer.Fn, field.Name)
			}
		}
		for field, fieldIndex := range typed.FieldIndices {
			fieldName, found := lastNamedToken(analysis.tokensFor(field.Span.File), field.Span, field.Name)
			if !found || fieldName.Start != reference.Start || field.Span.File != reference.File {
				continue
			}
			objectType := typed.ExprTypes[field.Object].Name
			objectType = strings.TrimPrefix(strings.TrimPrefix(objectType, "ref mut "), "ref ")
			structure := typed.Structs[objectType]
			if structure != nil && fieldIndex >= 0 && fieldIndex < len(structure.Fields) {
				return findNamedToken(analysis.tokensFor(structure.Fields[fieldIndex].Span.File), structure.Fields[fieldIndex].Span, field.Name, false)
			}
		}
		for expression, tag := range typed.EnumTags {
			variantName, variantSpan, matched := enumVariantToken(analysis.tokensFor(expression.SourceSpan().File), expression)
			if !matched || variantSpan.Start != reference.Start || variantSpan.File != reference.File || variantName != name {
				continue
			}
			enumType := typed.ExprTypes[expression].Name
			if enumType == "" {
				switch node := expression.(type) {
				case *parser.FieldExpr:
					if base, ok := node.Object.(*parser.NameExpr); ok {
						enumType = base.Name
					}
				case *parser.CallExpr:
					if field, ok := node.Callee.(*parser.FieldExpr); ok {
						if base, ok := field.Object.(*parser.NameExpr); ok {
							enumType = base.Name
						}
					}
				}
			}
			enum := typed.Enums[enumType]
			if enum == nil {
				if base, _, generic := strings.Cut(enumType, "<"); generic {
					enum = typed.Enums[base]
				}
			}
			if enum != nil && tag >= 0 && tag < len(enum.Variants) {
				return findNamedToken(analysis.tokensFor(enum.Variants[tag].Span.File), enum.Variants[tag].Span, variantName, false)
			}
		}
	}
	if typed != nil && program != nil {
		for _, declaration := range program.Declarations {
			declarationTokens := analysis.tokensFor(declaration.SourceSpan().File)
			switch node := declaration.(type) {
			case *parser.StructDecl:
				if node.Name == name {
					if span, ok := declarationNameToken(declarationTokens, node.Span, lexer.Struct, name); ok {
						return span, true
					}
				}
			case *parser.EnumDecl:
				if node.Name == name {
					if span, ok := declarationNameToken(declarationTokens, node.Span, lexer.Enum, name); ok {
						return span, true
					}
				}
			case *parser.InterfaceDecl:
				if node.Name == name {
					if span, ok := declarationNameToken(declarationTokens, node.Span, lexer.Interface, name); ok {
						return span, true
					}
				}
			case *parser.TypeAlias:
				if node.Name == name {
					if span, ok := declarationNameToken(declarationTokens, node.Span, lexer.Type, name); ok {
						return span, true
					}
				}
			}
		}
	}
	return findDeclarationDefinition(analysis, program, reference, name)
}

func lastIdentifierTokenMatches(tokens []lexer.Token, span, reference source.Span, name string) bool {
	var last *lexer.Token
	for index := range tokens {
		token := &tokens[index]
		if token.Kind == lexer.Identifier && token.Span.Start >= span.Start && token.Span.End <= span.End {
			last = token
		}
	}
	return last != nil && last.Text == name && last.Span == reference
}

func functionNameToken(tokens []lexer.Token, span source.Span) (source.Span, bool) {
	seenFunctionKeyword := false
	for _, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End {
			continue
		}
		if !seenFunctionKeyword {
			if token.Kind == lexer.Fn {
				seenFunctionKeyword = true
			}
			continue
		}
		if token.Kind == lexer.Identifier {
			return token.Span, true
		}
	}
	return source.Span{}, false
}

func enumVariantToken(tokens []lexer.Token, expression parser.Expr) (string, source.Span, bool) {
	switch node := expression.(type) {
	case *parser.NameExpr:
		return node.Name, node.Span, true
	case *parser.FieldExpr:
		return node.Name, lastNamedTokenOrSpan(tokens, node.Span, node.Name), true
	case *parser.CallExpr:
		switch callee := node.Callee.(type) {
		case *parser.NameExpr:
			return callee.Name, callee.Span, true
		case *parser.FieldExpr:
			return callee.Name, lastNamedTokenOrSpan(tokens, callee.Span, callee.Name), true
		}
	}
	return "", source.Span{}, false
}

func findDeclarationDefinition(analysis *lspAnalysis, program *parser.Program, reference source.Span, name string) (source.Span, bool) {
	if program == nil {
		return source.Span{}, false
	}
	find := func(span source.Span, keyword lexer.Kind) (source.Span, bool) {
		return declarationNameToken(analysis.tokensFor(span.File), span, keyword, name)
	}
	for _, declaration := range program.Declarations {
		declarationTokens := analysis.tokensFor(declaration.SourceSpan().File)
		switch node := declaration.(type) {
		case *parser.Function:
			if span, ok := functionNameToken(declarationTokens, node.Span); ok && span == reference {
				return span, true
			}
		case *parser.Constant:
			if node.Name == name {
				if span, ok := find(node.Span, lexer.Const); ok && span == reference {
					return span, true
				}
			}
		case *parser.TypeAlias:
			if node.Name == name {
				if span, ok := find(node.Span, lexer.Type); ok && span == reference {
					return span, true
				}
			}
		case *parser.StructDecl:
			if node.Name == name {
				if span, ok := find(node.Span, lexer.Struct); ok && span == reference {
					return span, true
				}
			}
			for _, field := range node.Fields {
				if field.Name == name {
					if span, ok := findNamedToken(analysis.tokensFor(field.Span.File), field.Span, name, false); ok && span == reference {
						return span, true
					}
				}
			}
		case *parser.EnumDecl:
			if node.Name == name {
				if span, ok := find(node.Span, lexer.Enum); ok && span == reference {
					return span, true
				}
			}
			for _, variant := range node.Variants {
				if variant.Name == name {
					if span, ok := findNamedToken(analysis.tokensFor(variant.Span.File), variant.Span, name, false); ok && span == reference {
						return span, true
					}
				}
			}
		case *parser.InterfaceDecl:
			if node.Name == name {
				if span, ok := find(node.Span, lexer.Interface); ok && span == reference {
					return span, true
				}
			}
		case *parser.ImplDecl:
			for _, method := range node.Methods {
				if method.Name == name {
					if span, ok := find(method.Span, lexer.Fn); ok && span == reference {
						return span, true
					}
				}
			}
		}
	}
	return source.Span{}, false
}

func declarationNameToken(tokens []lexer.Token, span source.Span, keyword lexer.Kind, name string) (source.Span, bool) {
	seenKeyword := false
	for _, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End {
			continue
		}
		if !seenKeyword {
			if token.Kind == keyword {
				seenKeyword = true
			}
			continue
		}
		if token.Kind == lexer.Identifier && token.Text == name {
			return token.Span, true
		}
	}
	return source.Span{}, false
}

func findNamedToken(tokens []lexer.Token, span source.Span, name string, last bool) (source.Span, bool) {
	var found source.Span
	matched := false
	for _, token := range tokens {
		if token.Kind != lexer.Identifier || token.Text != name || token.Span.Start < span.Start || token.Span.End > span.End {
			continue
		}
		found, matched = token.Span, true
		if !last {
			break
		}
	}
	return found, matched
}

func lastNamedToken(tokens []lexer.Token, span source.Span, name string) (source.Span, bool) {
	return findNamedToken(tokens, span, name, true)
}

func lastNamedTokenOrSpan(tokens []lexer.Token, span source.Span, name string) source.Span {
	if found, ok := lastNamedToken(tokens, span, name); ok {
		return found
	}
	return span
}

func semanticTokenClassifications(tokens []lexer.Token, program *parser.Program, typed *sema.Result) map[int]int {
	classes := make(map[int]int)
	typeNames := map[string]int{
		"byte": 1, "i8": 1, "i16": 1, "i32": 1, "i64": 1, "i128": 1,
		"u8": 1, "u16": 1, "u32": 1, "u64": 1, "u128": 1, "int": 1, "uint": 1,
		"f32": 1, "f64": 1, "bool": 1, "char": 1, "str": 1, "void": 1, "Self": 1,
		"Option": 1, "Result": 1,
	}
	importAliases := make(map[string]bool)
	if program != nil {
		for _, imported := range program.Imports {
			alias := imported.Alias
			if alias == "" {
				alias = filepath.Base(filepath.FromSlash(imported.Path))
			} else {
				markNamedToken(tokens, imported.Span, alias, 0, classes)
			}
			importAliases[alias] = true
		}
		for _, declaration := range program.Declarations {
			switch node := declaration.(type) {
			case *parser.StructDecl:
				typeNames[node.Name] = 1
			case *parser.EnumDecl:
				typeNames[node.Name] = 1
			case *parser.InterfaceDecl:
				typeNames[node.Name] = 1
			case *parser.TypeAlias:
				typeNames[node.Name] = 1
			}
		}
		for _, declaration := range program.Declarations {
			switch node := declaration.(type) {
			case *parser.Function:
				markDeclarationToken(tokens, node.Span, lexer.Fn, node.Name, 11, classes)
				parameters := genericParameterSet(node.TypeParameters)
				markGenericParameterDeclarations(tokens, node.Span, lexer.Fn, node.Name, parameters, classes)
				markParameterAndTypeTokens(tokens, node.Parameters, typeNames, parameters, importAliases, classes)
				markFunctionResultType(tokens, node, typeNames, parameters, importAliases, classes)
				if node.Body != nil {
					markLocalTypeAnnotations(tokens, node.Body.Span, typeNames, parameters, importAliases, classes)
				}
			case *parser.Constant:
				markDeclarationToken(tokens, node.Span, lexer.Const, node.Name, 8, classes)
				if span, ok := typeTokensAfter(tokens, node.Span, lexer.Colon, lexer.Equal); ok {
					markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
				}
			case *parser.TypeAlias:
				markDeclarationToken(tokens, node.Span, lexer.Type, node.Name, 1, classes)
				if span, ok := typeTokensAfter(tokens, node.Span, lexer.Equal); ok {
					markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
				}
			case *parser.StructDecl:
				markDeclarationToken(tokens, node.Span, lexer.Struct, node.Name, 5, classes)
				for _, field := range node.Fields {
					markNamedToken(tokens, field.Span, field.Name, 9, classes)
					if span, ok := typeTokensAfter(tokens, field.Span, lexer.Colon); ok {
						markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
					}
				}
			case *parser.EnumDecl:
				markDeclarationToken(tokens, node.Span, lexer.Enum, node.Name, 3, classes)
				typeParameters := genericParameterSet(node.TypeParameters)
				markGenericParameterDeclarations(tokens, node.Span, lexer.Enum, node.Name, typeParameters, classes)
				for _, variant := range node.Variants {
					markNamedToken(tokens, variant.Span, variant.Name, 10, classes)
					for _, field := range variant.Fields {
						if field.Name != "" {
							markNamedToken(tokens, field.Span, field.Name, 9, classes)
							if span, ok := typeTokensAfter(tokens, field.Span, lexer.Colon); ok {
								markTypeTokens(tokens, span, typeNames, typeParameters, importAliases, classes)
							}
						} else {
							markTypeTokens(tokens, field.Span, typeNames, typeParameters, importAliases, classes)
						}
					}
				}
			case *parser.InterfaceDecl:
				markDeclarationToken(tokens, node.Span, lexer.Interface, node.Name, 4, classes)
				for _, method := range node.Methods {
					markNamedToken(tokens, method.Span, method.Name, 12, classes)
					markParameterAndTypeTokens(tokens, method.Parameters, typeNames, nil, importAliases, classes)
					if span, ok := typeTokensAfter(tokens, method.Span, lexer.Arrow); ok {
						markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
					}
				}
			case *parser.ImplDecl:
				if span, ok := typeTokensAfter(tokens, node.Span, lexer.Impl, lexer.LBrace); ok {
					markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
				}
				for _, method := range node.Methods {
					markDeclarationToken(tokens, method.Span, lexer.Fn, method.Name, 12, classes)
					parameters := genericParameterSet(method.TypeParameters)
					markGenericParameterDeclarations(tokens, method.Span, lexer.Fn, method.Name, parameters, classes)
					markParameterAndTypeTokens(tokens, method.Parameters, typeNames, parameters, importAliases, classes)
					markFunctionResultType(tokens, method, typeNames, parameters, importAliases, classes)
					if method.Body != nil {
						markLocalTypeAnnotations(tokens, method.Body.Span, typeNames, parameters, importAliases, classes)
					}
				}
			}
		}
	}
	if typed == nil {
		markExplicitGenericTypeArguments(tokens, typeNames, importAliases, classes)
		return classes
	}
	for name := range typed.FunctionValues {
		classes[name.Span.Start] = 11
	}
	for field := range typed.FieldIndices {
		markLastNamedToken(tokens, field.Span, field.Name, 9, classes)
	}
	for call := range typed.MethodCalls {
		if field, ok := call.Callee.(*parser.FieldExpr); ok {
			markLastNamedToken(tokens, field.Span, field.Name, 12, classes)
		}
	}
	for expression := range typed.EnumTags {
		switch node := expression.(type) {
		case *parser.NameExpr:
			classes[node.Span.Start] = 10
		case *parser.FieldExpr:
			markLastNamedToken(tokens, node.Span, node.Name, 10, classes)
			markTypePath(tokens, node.Object, typeNames, importAliases, classes)
		case *parser.CallExpr:
			if field, ok := node.Callee.(*parser.FieldExpr); ok {
				markLastNamedToken(tokens, field.Span, field.Name, 10, classes)
				markTypePath(tokens, field.Object, typeNames, importAliases, classes)
			}
		}
	}
	for expression := range typed.ExprTypes {
		switch node := expression.(type) {
		case *parser.StructLiteralExpr:
			span := source.Span{Start: node.Span.Start, End: node.Span.End, File: node.Span.File}
			if typeEnd := firstTokenStart(tokens, node.Span, lexer.LBrace); typeEnd > span.Start {
				span.End = typeEnd
				markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
			}
		case *parser.CastExpr:
			if span, ok := typeTokensAfter(tokens, node.Span, lexer.As); ok {
				markTypeTokens(tokens, span, typeNames, nil, importAliases, classes)
			}
		}
	}
	markExplicitGenericTypeArguments(tokens, typeNames, importAliases, classes)
	return classes
}

func markExplicitGenericTypeArguments(tokens []lexer.Token, typeNames map[string]int, importAliases map[string]bool, classes map[int]int) {
	for index := 0; index+2 < len(tokens); index++ {
		if tokens[index].Kind != lexer.ColonColon || tokens[index+1].Kind != lexer.Less {
			continue
		}
		start := index + 2
		depth := 1
		for end := start; end < len(tokens); end++ {
			switch tokens[end].Kind {
			case lexer.Less:
				depth++
			case lexer.Greater:
				depth--
			case lexer.ShiftRight:
				depth -= 2
			}
			if depth <= 0 {
				if start < end {
					markTypeTokens(tokens, source.Span{Start: tokens[start].Span.Start, End: tokens[end].Span.Start, File: tokens[index].Span.File}, typeNames, nil, importAliases, classes)
				}
				break
			}
		}
	}
}

func markParameterAndTypeTokens(tokens []lexer.Token, parameters []parser.Parameter, typeNames map[string]int, typeParameters, importAliases map[string]bool, classes map[int]int) {
	for _, parameter := range parameters {
		markNamedToken(tokens, parameter.Span, parameter.Name, 7, classes)
		if span, ok := typeTokensAfter(tokens, parameter.Span, lexer.Colon); ok {
			markTypeTokens(tokens, span, typeNames, typeParameters, importAliases, classes)
		}
	}
}

func genericParameterSet(parameters []string) map[string]bool {
	result := make(map[string]bool, len(parameters))
	for _, parameter := range parameters {
		result[parameter] = true
	}
	return result
}

func markGenericParameterDeclarations(tokens []lexer.Token, span source.Span, keyword lexer.Kind, name string, parameters map[string]bool, classes map[int]int) {
	if len(parameters) == 0 {
		return
	}
	seenKeyword, seenName, inParameters := false, false, false
	depth := 0
	for _, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End {
			continue
		}
		if !seenKeyword {
			if token.Kind == keyword {
				seenKeyword = true
			}
			continue
		}
		if !seenName {
			if token.Kind == lexer.Identifier && token.Text == name {
				seenName = true
			}
			continue
		}
		if !inParameters {
			if token.Kind == lexer.Less {
				inParameters = true
				depth = 1
			}
			if token.Kind == lexer.LParen || token.Kind == lexer.LBrace {
				return
			}
			continue
		}
		switch token.Kind {
		case lexer.Less:
			depth++
		case lexer.Greater:
			depth--
		case lexer.ShiftRight:
			depth -= 2
		}
		if token.Kind == lexer.Identifier && parameters[token.Text] {
			classes[token.Span.Start] = 6
		}
		if depth <= 0 {
			return
		}
	}
}

func markTypeTokens(tokens []lexer.Token, span source.Span, typeNames map[string]int, typeParameters, importAliases map[string]bool, classes map[int]int) {
	for i, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End || token.Kind != lexer.Identifier {
			continue
		}
		if typeParameters[token.Text] {
			classes[token.Span.Start] = 6
			continue
		}
		if tokenType, exists := typeNames[token.Text]; exists {
			classes[token.Span.Start] = tokenType
		}
		if importAliases[token.Text] && i+2 < len(tokens) && tokens[i+1].Kind == lexer.Dot && tokens[i+2].Kind == lexer.Identifier && tokens[i+2].Span.End <= span.End {
			classes[token.Span.Start] = 0
			classes[tokens[i+2].Span.Start] = 1
		}
	}
}

func markTypePath(tokens []lexer.Token, expression parser.Expr, typeNames map[string]int, importAliases map[string]bool, classes map[int]int) {
	switch node := expression.(type) {
	case *parser.NameExpr:
		if tokenType, exists := typeNames[node.Name]; exists {
			classes[node.Span.Start] = tokenType
		} else if importAliases[node.Name] {
			classes[node.Span.Start] = 0
		}
	case *parser.FieldExpr:
		markTypePath(tokens, node.Object, typeNames, importAliases, classes)
		if tokenIndex := tokenAtSpanStart(tokens, node.Span.Start); tokenIndex >= 0 && tokens[tokenIndex].Text == node.Name {
			classes[tokens[tokenIndex].Span.Start] = 1
		}
	}
}

func markFunctionResultType(tokens []lexer.Token, function *parser.Function, typeNames map[string]int, typeParameters, importAliases map[string]bool, classes map[int]int) {
	if function == nil || function.Body == nil {
		return
	}
	seenKeyword, seenName := false, false
	parameterDepth := 0
	parametersClosed := false
	for _, token := range tokens {
		if token.Span.Start < function.Span.Start || token.Span.End > function.Span.End {
			continue
		}
		if !seenKeyword {
			if token.Kind == lexer.Fn {
				seenKeyword = true
			}
			continue
		}
		if !seenName {
			if token.Kind == lexer.Identifier && token.Text == function.Name {
				seenName = true
			}
			continue
		}
		if !parametersClosed {
			if token.Kind == lexer.LParen {
				parameterDepth++
			} else if token.Kind == lexer.RParen {
				parameterDepth--
				if parameterDepth == 0 {
					parametersClosed = true
				}
			}
			continue
		}
		if token.Kind == lexer.Arrow {
			end := function.Body.Span.Start
			if end > token.Span.End {
				markTypeTokens(tokens, source.Span{Start: token.Span.End, End: end, File: token.Span.File}, typeNames, typeParameters, importAliases, classes)
			}
			return
		}
		if token.Span.Start >= function.Body.Span.Start {
			return
		}
	}
}

func markLocalTypeAnnotations(tokens []lexer.Token, span source.Span, typeNames map[string]int, typeParameters, importAliases map[string]bool, classes map[int]int) {
	for index, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End || token.Kind != lexer.Let && token.Kind != lexer.Var {
			continue
		}
		colon, equal := -1, -1
		for next := index + 1; next < len(tokens) && tokens[next].Span.Start < span.End; next++ {
			if tokens[next].Kind == lexer.Semicolon || tokens[next].Kind == lexer.RBrace {
				break
			}
			if tokens[next].Kind == lexer.Equal {
				equal = next
				break
			}
			if tokens[next].Kind == lexer.Colon && colon < 0 {
				colon = next
			}
		}
		if colon >= 0 {
			end := span.End
			if equal > colon {
				end = tokens[equal].Span.Start
			} else {
				for next := colon + 1; next < len(tokens) && tokens[next].Span.Start < span.End; next++ {
					if tokens[next].Kind == lexer.Semicolon || tokens[next].Kind == lexer.RBrace {
						end = tokens[next].Span.Start
						break
					}
				}
			}
			markTypeTokens(tokens, source.Span{Start: tokens[colon].Span.End, End: end, File: token.Span.File}, typeNames, typeParameters, importAliases, classes)
		}
	}
}

func typeTokensAfter(tokens []lexer.Token, span source.Span, delimiter lexer.Kind, stops ...lexer.Kind) (source.Span, bool) {
	startIndex := -1
	for index, token := range tokens {
		if token.Span.Start >= span.Start && token.Span.End <= span.End && token.Kind == delimiter {
			startIndex = index + 1
			break
		}
	}
	if startIndex < 0 || startIndex >= len(tokens) || tokens[startIndex].Span.Start >= span.End {
		return source.Span{}, false
	}
	end := span.End
	for index := startIndex; index < len(tokens) && tokens[index].Span.Start < span.End; index++ {
		for _, stop := range stops {
			if tokens[index].Kind == stop {
				end = tokens[index].Span.Start
				return source.Span{Start: tokens[startIndex].Span.Start, End: end, File: span.File}, end > tokens[startIndex].Span.Start
			}
		}
	}
	return source.Span{Start: tokens[startIndex].Span.Start, End: end, File: span.File}, end > tokens[startIndex].Span.Start
}

func firstTokenStart(tokens []lexer.Token, span source.Span, kind lexer.Kind) int {
	for _, token := range tokens {
		if token.Span.Start >= span.Start && token.Span.End <= span.End && token.Kind == kind {
			return token.Span.Start
		}
	}
	return -1
}

func tokenAtSpanStart(tokens []lexer.Token, start int) int {
	for index, token := range tokens {
		if token.Span.Start == start {
			return index
		}
	}
	return -1
}

func markDeclarationToken(tokens []lexer.Token, span source.Span, keyword lexer.Kind, name string, tokenType int, classes map[int]int) {
	seenKeyword := false
	for _, token := range tokens {
		if token.Span.Start < span.Start || token.Span.End > span.End {
			continue
		}
		if !seenKeyword {
			if token.Kind == keyword {
				seenKeyword = true
			}
			continue
		}
		if token.Kind == lexer.Identifier && token.Text == name {
			classes[token.Span.Start] = tokenType
			return
		}
	}
}

func markNamedToken(tokens []lexer.Token, span source.Span, name string, tokenType int, classes map[int]int) {
	for _, token := range tokens {
		if token.Span.Start >= span.Start && token.Span.End <= span.End && token.Kind == lexer.Identifier && token.Text == name {
			classes[token.Span.Start] = tokenType
			return
		}
	}
}

func markLastNamedToken(tokens []lexer.Token, span source.Span, name string, tokenType int, classes map[int]int) {
	matched := -1
	for index, token := range tokens {
		if token.Span.Start >= span.Start && token.Span.End <= span.End && token.Kind == lexer.Identifier && token.Text == name {
			matched = index
		}
	}
	if matched >= 0 {
		classes[tokens[matched].Span.Start] = tokenType
	}
}

type absoluteSemanticToken struct {
	line, character, length, tokenType int
}

func semanticTokenType(kind lexer.Kind) (int, bool) {
	switch kind {
	case lexer.Identifier:
		return 8, true // variable
	case lexer.Integer, lexer.Float:
		return 17, true // number
	case lexer.String, lexer.RawString, lexer.ByteString, lexer.InterpolatedString, lexer.Character:
		return 16, true // string
	case lexer.Module, lexer.Import, lexer.As, lexer.Pub, lexer.Fn, lexer.Let, lexer.Var, lexer.Const,
		lexer.Struct, lexer.Enum, lexer.Interface, lexer.Impl, lexer.Type, lexer.If, lexer.Else, lexer.Match,
		lexer.For, lexer.In, lexer.While, lexer.Loop, lexer.Break, lexer.Continue, lexer.Return, lexer.Defer,
		lexer.Spawn, lexer.Scope, lexer.Select, lexer.Case, lexer.Default, lexer.Unsafe, lexer.True, lexer.False,
		lexer.Mut, lexer.Ref:
		return 13, true // keyword
	case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent, lexer.Ampersand, lexer.Pipe,
		lexer.Caret, lexer.Tilde, lexer.Bang, lexer.Equal, lexer.Less, lexer.Greater, lexer.PlusEqual,
		lexer.MinusEqual, lexer.StarEqual, lexer.SlashEqual, lexer.PercentEqual, lexer.AmpersandEqual,
		lexer.PipeEqual, lexer.CaretEqual, lexer.ShiftLeft, lexer.ShiftRight, lexer.ShiftLeftEqual,
		lexer.ShiftRightEqual, lexer.EqualEqual, lexer.BangEqual, lexer.LessEqual, lexer.GreaterEqual,
		lexer.AndAnd, lexer.OrOr, lexer.Arrow, lexer.FatArrow, lexer.Question:
		return 18, true // operator
	default:
		return 0, false
	}
}

func semanticTokenSegments(file *source.File, span source.Span, tokenType int) []absoluteSemanticToken {
	start, end := span.Start, span.End
	if start < 0 {
		start = 0
	}
	if end > len(file.Text) {
		end = len(file.Text)
	}
	if end <= start {
		return nil
	}
	var segments []absoluteSemanticToken
	for start < end {
		lineEnd := start
		for lineEnd < end && file.Text[lineEnd] != '\n' {
			lineEnd++
		}
		visibleEnd := lineEnd
		if visibleEnd > start && file.Text[visibleEnd-1] == '\r' {
			visibleEnd--
		}
		if visibleEnd > start {
			beginPosition := positionAtUTF16(file, start)
			endPosition := positionAtUTF16(file, visibleEnd)
			segments = append(segments, absoluteSemanticToken{line: beginPosition.Line, character: beginPosition.Character, length: endPosition.Character - beginPosition.Character, tokenType: tokenType})
		}
		if lineEnd >= end {
			break
		}
		start = lineEnd + 1
	}
	return segments
}

func (s *languageServer) publishDiagnostics(doc *lspDocument) {
	path, err := filePathFromURI(doc.uri)
	if err != nil {
		return
	}
	analysis := s.analyzeDocument(doc, path)
	s.publishAnalysisDiagnostics(analysis)
}

func (s *languageServer) publishAnalysisDiagnostics(analysis *lspAnalysis) {
	files := make([]*source.File, 0, len(analysis.files))
	for _, file := range analysis.files {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	groupKey := lspDiagnosticGroupKey(analysis, files)
	current := make(map[string]struct{}, len(files))
	for _, file := range files {
		uri := s.documentURI(file.Name)
		current[uri] = struct{}{}
		out := make([]lspDiagnostic, 0)
		for _, diagnostic := range analysis.diagnostics {
			if lspPathKey(diagnostic.Span.File) != lspPathKey(file.Name) {
				continue
			}
			severity := 1
			if diagnostic.Severity == session.SeverityWarning {
				severity = 2
			}
			out = append(out, lspDiagnostic{
				Range:    lspRange{Start: positionAtUTF16(file, diagnostic.Span.Start), End: positionAtUTF16(file, diagnostic.Span.End)},
				Severity: severity,
				Code:     diagnostic.Code,
				Source:   "vex",
				Message:  diagnostic.Message,
			})
		}
		params := map[string]any{"uri": uri, "diagnostics": out}
		if openDoc := s.documents[uri]; openDoc != nil {
			params["version"] = openDoc.version
		}
		s.writeErr = s.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": params})
	}
	if groupKey == "" {
		return
	}
	if s.diagnosticSets == nil {
		s.diagnosticSets = make(map[string]map[string]struct{})
	}
	for uri := range s.diagnosticSets[groupKey] {
		if _, remains := current[uri]; !remains {
			s.writeErr = s.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{"uri": uri, "diagnostics": []lspDiagnostic{}}})
		}
	}
	s.diagnosticSets[groupKey] = current
}

func lspDiagnosticGroupKey(analysis *lspAnalysis, files []*source.File) string {
	if analysis == nil || len(files) == 0 {
		return ""
	}
	if analysis.projectRoot != "" {
		module := ""
		if analysis.program != nil {
			module = analysis.program.Module
		}
		return "module:" + lspPathKey(filepath.Dir(analysis.projectRoot)) + ":" + module
	}
	module := ""
	if analysis.program != nil {
		module = analysis.program.Module
	}
	return "module:" + lspPathKey(filepath.Dir(files[0].Name)) + ":" + module
}

func (s *languageServer) clearDiagnosticsURI(uri string) {
	s.writeErr = s.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{"uri": uri, "diagnostics": []lspDiagnostic{}}})
	for _, set := range s.diagnosticSets {
		delete(set, uri)
	}
}

func filePathFromURI(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "file" || (parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost")) {
		return "", fmt.Errorf("not a local file URI")
	}
	path := filepath.FromSlash(parsed.Path)
	if len(path) >= 3 && path[0] == '\\' && path[2] == ':' {
		path = path[1:]
	}
	if path == "" {
		return "", fmt.Errorf("empty file path")
	}
	return filepath.Clean(path), nil
}

func positionAtUTF16(file *source.File, offset int) lspPosition {
	if offset < 0 {
		offset = 0
	}
	if offset > len(file.Text) {
		offset = len(file.Text)
	}
	line, _ := file.LineColumn(offset)
	line--
	lineStart := offset
	for lineStart > 0 && file.Text[lineStart-1] != '\n' {
		lineStart--
	}
	column := 0
	for at := lineStart; at < offset; {
		r, size := utf8.DecodeRune(file.Text[at:offset])
		if size == 0 {
			break
		}
		column += len(utf16.Encode([]rune{r}))
		at += size
	}
	return lspPosition{Line: line, Character: column}
}

func byteOffsetAtUTF16(file *source.File, position lspPosition) int {
	if position.Line < 0 || position.Character < 0 {
		return 0
	}
	line := 0
	start := 0
	for i, b := range file.Text {
		if line == position.Line {
			break
		}
		if b == '\n' {
			line++
			start = i + 1
		}
	}
	if line < position.Line {
		return len(file.Text)
	}
	end := start
	for end < len(file.Text) && file.Text[end] != '\n' {
		end++
	}
	if end > start && file.Text[end-1] == '\r' {
		end--
	}
	units := 0
	for at := start; at < end; {
		r, size := utf8.DecodeRune(file.Text[at:end])
		if size == 0 {
			break
		}
		runeUnits := len(utf16.Encode([]rune{r}))
		if units+runeUnits > position.Character {
			return at
		}
		units += runeUnits
		at += size
		if units == position.Character {
			return at
		}
	}
	return end
}

func readLSPMessage(reader *bufio.Reader) ([]byte, error) {
	contentLength := -1
	headerBytes := 0
	for {
		line, err := readLSPHeaderLine(reader, 8192-headerBytes)
		headerBytes += len(line)
		if err != nil {
			if errors.Is(err, io.EOF) && headerBytes == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("read LSP headers: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("malformed LSP header")
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			if contentLength != -1 {
				return nil, fmt.Errorf("duplicate Content-Length header")
			}
			parsed, parseErr := strconv.Atoi(strings.TrimSpace(value))
			if parseErr != nil || parsed < 0 || parsed > maxLSPMessageBytes {
				return nil, fmt.Errorf("invalid LSP Content-Length")
			}
			contentLength = parsed
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing LSP Content-Length header")
	}
	message := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, message); err != nil {
		return nil, fmt.Errorf("read LSP message body: %w", err)
	}
	return message, nil
}

func readLSPHeaderLine(reader *bufio.Reader, remaining int) (string, error) {
	if remaining <= 0 {
		return "", fmt.Errorf("LSP headers exceed 8192 bytes")
	}
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > remaining {
			return "", fmt.Errorf("LSP headers exceed 8192 bytes")
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return string(line), err
	}
}

func (s *languageServer) write(message any) error {
	if s.writeMu != nil {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return err
	}
	_, err = s.out.Write(data)
	return err
}
