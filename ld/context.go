// Copyright 2015-2017 Piprate Limited
// Copyright 2025 Siemens AG
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ld

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	ignoredKeywordPattern = regexp.MustCompile("^@[a-zA-Z]+$")
	invalidPrefixPattern  = regexp.MustCompile("[:/]")
	iriLikeTermPattern    = regexp.MustCompile(`(?::[^:])|/`)

	nonTermDefKeys = map[string]bool{
		"@base":      true,
		"@direction": true,
		"@import":    true,
		"@language":  true,
		"@protected": true,
		"@version":   true,
		"@vocab":     true,
	}
)

// Context represents a JSON-LD context and provides easy access to specific
// keys and operations.
type Context struct {
	Values          *Values
	TermDefinitions map[string]*TermDefinition
	Protected       map[string]bool // @protected terms

	options         *JsonLdOptions
	inverse         map[string]interface{} // cache for inverse context
	previousContext *Context
	prefixIndex     []FastCurieEntry // see prefixes

	// termBaseURL is the base URL of the local context whose terms are
	// being defined; createTermDefinition stores it in each definition.
	termBaseURL string

	// documents holds the context documents one JsonLdProcessor call has
	// dereferenced, by URL. Contexts derived from one another share it, so
	// the call loads each URL once (JSON-LD 1.1 API §4.1.2 step 5.2.4),
	// scoped contexts and @import included. It is nil on a Context the
	// caller builds, which keeps no documents between calls.
	documents map[string]*RemoteDocument

	// validated holds the scoped contexts validateScopedContext has checked
	// in this processor call. It is shared and nil like documents.
	validated map[scopedContextKey]*scopedChecks

	// shared holds what this processor call derived from language tags and
	// datatypes. It is shared and nil like documents.
	shared *sharedStrings

	// reads, while validateScopedContext checks a scoped context against
	// this context, collects every term looked up in it. It is not copied.
	reads map[string]bool

	// scopedApplied counts the scoped and node contexts this processor call
	// processed, toward JsonLdOptions.MaxScopedContexts: every phase of the
	// call shares it. It is nil on a Context the caller builds.
	scopedApplied *int

	// protectedNull holds the protected terms whose IRI mapping is null.
	// TermDefinitions keeps such a term as nil, which cannot carry the flag.
	protectedNull map[string]bool

	// base makes this context an overlay of base, used only to validate a
	// scoped context (§4.2.2 step 21) without copying the whole active
	// context for every term. TermDefinitions, Protected and protectedNull
	// hold the overlay's own changes and lookups fall back to base; removed
	// marks the terms the overlay deleted. base is not modified while an
	// overlay on it is in use, and an overlay is never returned to a caller.
	base    *Context
	removed map[string]bool

	// overrideProtected is set while parse defines the terms of a local
	// context, so a term that IRI expansion defines first as a dependency
	// gets the same protected check as when the loop reaches it.
	overrideProtected bool
}

type Values struct {
	Vocab       *string  // @vocab
	Base        string   // @base IRI against which to resolve those relative IRI references which are otherwise interpreted relative to the document
	Direction   string   // @direction
	Version     *float64 // @version
	Language    string   // @language
	HasLanguage bool     // whether @language is set

	processingMode string // JSON-LD processingMode based on @version and/or JsonLdOptions
}

// TermDefinition is an expanded term definition, see § 9.15.1 (https://www.w3.org/TR/json-ld11/#expanded-term-definition).
type TermDefinition struct {
	ID           string   // The @id mapping for the term
	Reverse      bool     // Indicates if the term is defined with @reverse
	Container    []string // The @container mapping for the term
	Type         string   // The @type mapping for the term
	Nest         string   // If the expanded term definition contains the @nest keyword, its value MUST be either @nest, or a term which expands to @nest.
	Context      any      // The @context mapping for the term
	HasContext   bool     // Indicates if the @context key is set (might be set to "null" which has a different semantic than being just absent, i.e. nil)
	Prefix       *bool    // Indicates if the term is a prefix (@prefix)
	Index        string   // If the expanded term definition contains the @index keyword, its value MUST be an IRI, a compact IRI, or a term.
	Protected    bool     // Indicates if the term is protected (@protected)
	Direction    *string  // The @direction mapping for the term
	HasDirection bool     // Indicates if the @direction key is set (might be set to "null" which has a different semantic than being just absent, i.e. nil)
	Language     *string  // The @language mapping for the term (optional)
	HasLanguage  bool     // Indicates if the term explicitly specifies a language
	BaseURL      string   // The base URL of the context that defined the term; its scoped context resolves against it

}

func (td *TermDefinition) Copy() *TermDefinition {
	var result TermDefinition
	result.ID = td.ID
	result.Reverse = td.Reverse
	result.Container = td.Container
	result.Type = td.Type
	result.Context = td.Context
	result.HasContext = td.HasContext
	result.Prefix = td.Prefix
	result.Nest = td.Nest
	result.Index = td.Index
	result.Protected = td.Protected
	result.Direction = td.Direction
	result.HasDirection = td.HasDirection
	result.Language = td.Language
	result.HasLanguage = td.HasLanguage
	result.BaseURL = td.BaseURL
	return &result
}

// isPrefix reports the prefix flag; an unset flag is false.
func (td *TermDefinition) isPrefix() bool {
	return td.Prefix != nil && *td.Prefix
}

func DeepCompareTermDef(lhs *TermDefinition, rhs *TermDefinition, listOrderMatters bool) bool {
	return lhs.ID == rhs.ID &&
		lhs.Reverse == rhs.Reverse &&
		lhs.Type == rhs.Type &&
		lhs.HasContext == rhs.HasContext &&
		lhs.Nest == rhs.Nest &&
		lhs.Index == rhs.Index &&
		lhs.Protected == rhs.Protected &&
		lhs.isPrefix() == rhs.isPrefix() &&
		reflect.DeepEqual(lhs.Container, rhs.Container) &&
		reflect.DeepEqual(lhs.Direction, rhs.Direction) && lhs.HasDirection == rhs.HasDirection &&
		reflect.DeepEqual(lhs.Language, rhs.Language) && lhs.HasLanguage == rhs.HasLanguage &&
		DeepCompare(lhs.resolvedContext(), rhs.resolvedContext(), listOrderMatters)
}

// resolvedContext returns the scoped context with each context IRI resolved
// against the definition's base URL. A definition carries its base URL
// (JSON-LD 1.1 API §4.1), so one relative IRI read from two contexts may
// name two different scoped contexts.
func (td *TermDefinition) resolvedContext() interface{} {
	switch ctx := td.Context.(type) {
	case string:
		return Resolve(td.BaseURL, ctx)
	case []interface{}:
		resolved := make([]interface{}, len(ctx))
		for i, c := range ctx {
			if s, isString := c.(string); isString {
				resolved[i] = Resolve(td.BaseURL, s)
			} else {
				resolved[i] = c
			}
		}
		return resolved
	}
	return td.Context
}

// FastCurieEntry is an IRI that terms can be a prefix for.
type FastCurieEntry struct {
	iri    string
	terms  []string // shortest first
	parent int      // the entry with the longest IRI this one starts with, or -1
}

// NewContext creates and returns a new Context object.
func NewContext(values map[string]interface{}, options *JsonLdOptions) *Context {
	if options == nil {
		options = NewJsonLdOptions("")
	}

	context := &Context{
		Values:          &Values{},
		options:         options,
		TermDefinitions: make(map[string]*TermDefinition),
		Protected:       make(map[string]bool),
	}

	context.Values.Base = options.Base

	if values != nil {
		if val, ok := values["@vocab"]; ok {
			s := val.(string)
			context.Values.Vocab = &s
		}
		if val, ok := values["@language"]; ok {
			context.Values.Language = val.(string)
			context.Values.HasLanguage = true
		}
	}

	context.Values.processingMode = options.ProcessingMode

	return context
}

func (c *Context) AsMap() map[string]interface{} {
	if c.base != nil {
		return c.flat().AsMap()
	}
	res := map[string]interface{}{
		"values":          c.Values,
		"termDefinitions": c.TermDefinitions,
		"inverse":         c.inverse,
		"protected":       c.Protected,
		"fastCurieMap":    c.prefixIndex,
	}
	if c.previousContext != nil {
		res["previousContext"] = c.previousContext.AsMap()
	}
	return res
}

// CopyContext creates a full copy of the given context. A copy of an
// overlay is another overlay on it, which keeps scoped context validation
// linear in the number of terms.
func CopyContext(ctx *Context) *Context {
	if ctx.base != nil {
		return ctx.overlay()
	}
	context := NewContext(nil, ctx.options)
	context.documents = ctx.documents
	context.validated = ctx.validated
	context.shared = ctx.shared
	context.scopedApplied = ctx.scopedApplied
	if ctx.Values != nil {
		values := *ctx.Values
		context.Values = &values
	}

	for k, v := range ctx.TermDefinitions {
		context.TermDefinitions[k] = v
	}

	for k, v := range ctx.Protected {
		context.Protected[k] = v
	}

	if len(ctx.protectedNull) > 0 {
		context.protectedNull = make(map[string]bool, len(ctx.protectedNull))
		for k := range ctx.protectedNull {
			context.protectedNull[k] = true
		}
	}

	// do not copy c.inverse, because it will be regenerated

	if ctx.previousContext != nil {
		context.previousContext = CopyContext(ctx.previousContext)
	}

	return context
}

// overlay returns a context that reads through to c and keeps its own
// changes, so building it costs nothing in the number of terms of c.
func (c *Context) overlay() *Context {
	values := *c.Values
	return &Context{
		Values:          &values,
		TermDefinitions: make(map[string]*TermDefinition),
		Protected:       make(map[string]bool),
		options:         c.options,
		previousContext: c.previousContext,
		documents:       c.documents,
		validated:       c.validated,
		shared:          c.shared,
		scopedApplied:   c.scopedApplied,
		base:            c,
	}
}

// flat returns c, or for an overlay a full context with the same terms, for
// the operations that walk all terms. Validation never calls them today;
// flat keeps them correct if an overlay ever reaches them.
func (c *Context) flat() *Context {
	if c.base == nil {
		return c
	}
	f := c.base.flat()
	if f == c.base {
		f = CopyContext(f)
	}
	values := *c.Values
	f.Values = &values
	f.previousContext = c.previousContext
	for term := range c.removed {
		delete(f.TermDefinitions, term)
	}
	for term, td := range c.TermDefinitions {
		f.TermDefinitions[term] = td
	}
	for term := range c.Protected {
		f.Protected[term] = true
	}
	for term, isNull := range c.protectedNull {
		if !isNull {
			delete(f.protectedNull, term)
			continue
		}
		if f.protectedNull == nil {
			f.protectedNull = make(map[string]bool)
		}
		f.protectedNull[term] = true
	}
	return f
}

func (c *Context) termDefinition(term string) (*TermDefinition, bool) {
	for ctx := c; ctx != nil; ctx = ctx.base {
		if ctx.reads != nil {
			ctx.reads[term] = true
		}
		if td, ok := ctx.TermDefinitions[term]; ok {
			return td, true
		}
		if ctx.removed[term] {
			return nil, false
		}
	}
	return nil, false
}

func (c *Context) setTermDefinition(term string, td *TermDefinition) {
	c.TermDefinitions[term] = td
	delete(c.removed, term)
}

func (c *Context) removeTermDefinition(term string) {
	delete(c.TermDefinitions, term)
	if c.base == nil {
		return
	}
	if c.removed == nil {
		c.removed = make(map[string]bool)
	}
	c.removed[term] = true
}

// hasProtected reports whether any term is protected. Protected only grows.
func (c *Context) hasProtected() bool {
	for ctx := c; ctx != nil; ctx = ctx.base {
		if len(ctx.Protected) != 0 {
			return true
		}
	}
	return false
}

// isProtectedNull reads protectedNull through the overlays, where false
// records a flag an overlay cleared.
func (c *Context) isProtectedNull(term string) bool {
	for ctx := c; ctx != nil; ctx = ctx.base {
		if ctx.reads != nil {
			ctx.reads[term] = true
		}
		if isNull, ok := ctx.protectedNull[term]; ok {
			return isNull
		}
	}
	return false
}

func (c *Context) clearProtectedNull(term string) {
	if c.base == nil {
		delete(c.protectedNull, term)
		return
	}
	if c.protectedNull == nil {
		c.protectedNull = make(map[string]bool)
	}
	c.protectedNull[term] = false
}

// Parse processes a local context, retrieving any URLs as necessary, and
// returns a new active context.
// Refer to http://www.w3.org/TR/json-ld-api/#context-processing-algorithms for details
// TODO pyLD is doing a fair bit more in process_context(self, active_ctx, local_ctx, options)
// than just parsing the context. In particular, we need to check if additional logic is required
// to load remote scoped contexts.
func (c *Context) Parse(localContext interface{}) (*Context, error) {
	localContext, err := toJSONData(localContext)
	if err != nil {
		return nil, err
	}
	return c.parse(localContext, c.Values.Base, nil, false, true, false, false)
}

// DefaultMaxRemoteContexts is the limit used when
// JsonLdOptions.MaxRemoteContexts is zero. It counts across nesting and
// siblings, so a cycle or a context listing its child twice per level
// ends early.
const DefaultMaxRemoteContexts = 32

// remoteContexts tracks the remote contexts of one @context value: how many
// were processed, toward the limit of step 5.2.3, and the documents loaded
// for it when no processor call holds them.
type remoteContexts struct {
	loaded    map[string]*RemoteDocument
	processed int

	// included is the remote contexts list of §4.1.2: the context URLs on
	// the way here. What a recursion adds is taken back when it returns, as
	// it works on a copy (step 5.2.6), so a URL processed under an earlier
	// sibling's remote context is not on it. validating is the
	// algorithm's "validate scoped context" set to false (§4.2.2 step 21.3):
	// then a URL already included is not processed again (§4.1.2 step 5.2.2).
	included   map[string]bool
	validating bool
	// added lists the URLs this list gained, in order, so a recursion's
	// additions are taken back when it returns: the copy of step 5.2.6
	// without copying the list at every remote context.
	added []string
	// processedURLs collects, across one check, every URL it processed, so
	// the check's result is not reused where one of them would be skipped.
	processedURLs map[string]bool
	// peak is the highest processed count reached, nested checks included,
	// so a reused check stays within the processor limit of step 5.2.3
	// (MaxRemoteContexts, counted as loads).
	peak int
	// skipped records that step 5.2.2 skipped a context, so the result
	// depends on the remote contexts list and is not cached.
	skipped bool

	// validated stands in for Context.validated on a Context the caller
	// builds, so a scoped context that names itself is not checked again
	// while its own check runs.
	validated map[scopedContextKey]*scopedChecks
}

// loadContextDocument dereferences a context URL, or returns the document
// already loaded for it (JSON-LD 1.1 API §4.1.2 step 5.2.4): in this
// processor call, or else for this @context value. The document may be
// shared, so callers must not modify it.
func (c *Context) loadContextDocument(uri string, remote *remoteContexts) (*RemoteDocument, error) {
	cache := c.documents
	if cache == nil {
		cache = remote.loaded
	}
	if rd, loaded := cache[uri]; loaded {
		return rd, nil
	}
	rd, err := c.options.DocumentLoader.LoadDocument(uri)
	if err != nil {
		return nil, NewJsonLdError(LoadingRemoteContextFailed,
			fmt.Errorf("dereferencing a URL did not result in a valid JSON-LD context (%s): %w", uri, err))
	}
	if rd != nil {
		document, err := toJSONData(rd.Document)
		if err != nil {
			return nil, NewJsonLdError(LoadingRemoteContextFailed,
				fmt.Errorf("the context loaded from %s is not JSON data: %w", uri, err))
		}
		converted := *rd
		converted.Document = document
		rd = &converted
	}
	cache[uri] = rd
	return rd, nil
}

// parse processes a local context, retrieving any URLs as necessary, and
// returns a new active context.
//
// If parsingARemoteContext is true, localContext represents a remote context
// that has been parsed and sent into this method. This must be set to know
// whether to propagate the @base key from the context to the result.
func (c *Context) parse(localContext interface{}, baseURL string, remote *remoteContexts, parsingARemoteContext, propagate,
	protected, overrideProtected bool) (*Context, error) { //nolint:unparam
	if remote == nil {
		remote = &remoteContexts{loaded: make(map[string]*RemoteDocument)}
	}

	// normalize local context to an array of @context objects
	contexts := Arrayify(localContext)

	// no contexts in array, return current active context w/o changes
	if len(contexts) == 0 {
		return c, nil
	}

	// override propagate if first resolved context has `@propagate`
	firstCtxMap, isMap := contexts[0].(map[string]interface{})
	propagateVal, propagateFound := firstCtxMap["@propagate"]
	if isMap && propagateFound {
		// retrieve early, error checking done later
		if propagateBool, isBool := propagateVal.(bool); isBool {
			propagate = propagateBool
		}
	}

	// 1. Initialize result to the result of cloning active context.
	result := CopyContext(c)

	// track the previous context
	// if not propagating, make sure result has a previous context
	if !propagate && result.previousContext == nil {
		result.previousContext = c
	}

	// 3)
	for _, context := range contexts {
		// 3.1)
		if context == nil {
			// We can't nullify if there are protected terms and we're
			// not allowing overrides (e.g. processing a property term scoped context)
			if !overrideProtected && result.hasProtected() {
				return nil, NewJsonLdError(InvalidContextNullification,
					"tried to nullify a context with protected terms outside of a term definition.")
			}
			nullCtx := NewContext(nil, c.options)
			nullCtx.documents = c.documents
			nullCtx.validated = c.validated
			nullCtx.shared = c.shared
			nullCtx.scopedApplied = c.scopedApplied
			if !propagate {
				nullCtx.previousContext = result
			}
			result = nullCtx
			continue
		}

		var contextMap map[string]interface{}

		switch ctx := context.(type) {
		case *Context:
			result = ctx
		// 3.2)
		case string:
			uri := Resolve(baseURL, ctx)
			// JSON-LD 1.1 §4.1.2 step 5.2.3. JSON-LD 1.0 names the same
			// condition a recursive context inclusion.
			limit := c.options.MaxRemoteContexts
			if limit <= 0 {
				limit = DefaultMaxRemoteContexts
			}
			if remote.validating && remote.included[uri] {
				remote.skipped = true
				continue
			}
			if remote.included == nil {
				remote.included = make(map[string]bool)
			}
			if !remote.included[uri] {
				remote.included[uri] = true
				remote.added = append(remote.added, uri)
			}
			if remote.processedURLs != nil {
				remote.processedURLs[uri] = true
			}
			if remote.processed >= limit {
				if result.processingMode(1.0) {
					return nil, NewJsonLdError(RecursiveContextInclusion, uri)
				}
				return nil, NewJsonLdError(ContextOverflow, uri)
			}
			remote.processed++
			remote.peak = max(remote.peak, remote.processed)

			rd, err := c.loadContextDocument(uri, remote)
			if err != nil {
				return nil, err
			}
			remoteContextMap, isMap := rd.Document.(map[string]interface{})
			context, hasContextKey := remoteContextMap["@context"]
			if !isMap || !hasContextKey {
				// If the dereferenced document has no top-level JSON object
				// with an @context member
				return nil, NewJsonLdError(InvalidRemoteContext, context)
			}

			// JSON-LD 1.1 §4.1.2 step 5.2.6: process the remote context
			// with the documentUrl of the loaded context as base, so that
			// @import and nested context IRIs resolve next to it even after
			// a redirect. The active context's base stays the document base.
			ctxBase := rd.DocumentURL
			if ctxBase == "" {
				ctxBase = uri
			}
			// Step 5.2.6 passes a copy of remote contexts: what the remote
			// context adds stays on its own way, so it is taken back here.
			mark := len(remote.added)
			resultRef, err := result.parse(context, ctxBase, remote, true, true, false, overrideProtected)
			for _, added := range remote.added[mark:] {
				delete(remote.included, added)
			}
			remote.added = remote.added[:mark]
			if err != nil {
				return nil, err
			}
			result = resultRef
			// 3.2.5
			continue
		case map[string]interface{}:
			contextMap = ctx
		default:
			// 3.3
			return nil, NewJsonLdError(InvalidLocalContext, context)
		}

		pm := c.Values.processingMode

		if versionValue, versionPresent := contextMap["@version"]; versionPresent {
			ver, isVersion := versionNumber(versionValue)
			if !isVersion || ver != 1.1 {
				return nil, NewJsonLdError(InvalidVersionValue, fmt.Sprintf("unsupported JSON-LD version: %v", versionValue))
			}
			if pm == JsonLd_1_0 {
				return nil, NewJsonLdError(ProcessingModeConflict, fmt.Sprintf("@version: %v not compatible with %s", versionValue, pm))
			}
			result.Values.processingMode = JsonLd_1_1
			result.Values.Version = &ver
		} else if pm == "" {
			// if not set explicitly, set processingMode to "json-ld-1.0"
			result.Values.processingMode = JsonLd_1_0
		} else {
			result.Values.processingMode = pm
		}

		// handle @import
		if importValue, importFound := contextMap["@import"]; importFound {
			if result.processingMode(1.0) {
				return nil, NewJsonLdError(InvalidContextEntry, "@import may only be used in 1.1 mode")
			}
			importStr, isString := importValue.(string)
			if !isString {
				return nil, NewJsonLdError(InvalidImportValue, "@import must be a string")
			}
			uri := Resolve(baseURL, importStr)

			rd, err := c.loadContextDocument(uri, remote)
			if err != nil {
				return nil, err
			}
			importCtxDocMap, isMap := rd.Document.(map[string]interface{})
			context, hasContextKey := importCtxDocMap["@context"]
			if !isMap || !hasContextKey {
				// If the de-referenced document has no top-level JSON object
				// with an @context member
				return nil, NewJsonLdError(InvalidRemoteContext, context)
			}

			if importCtxMap, isMap := context.(map[string]interface{}); isMap {
				if _, found := importCtxMap["@import"]; found {
					return nil, NewJsonLdError(InvalidContextEntry,
						fmt.Sprintf("%s must not include @import entry", importStr))
				}

				// Step 5.6.7: merge into a new map, entries of the outer
				// context winning. The imported map belongs to the loader.
				merged := make(map[string]interface{}, len(importCtxMap)+len(contextMap))
				for k, v := range importCtxMap {
					merged[k] = v
				}
				for k, v := range contextMap {
					merged[k] = v
				}
				contextMap = merged
			} else {
				return nil, NewJsonLdError(InvalidRemoteContext, fmt.Sprintf("%s must be an object", importStr))
			}
		}

		// 3.4
		baseValue, basePresent := contextMap["@base"]
		if !parsingARemoteContext && basePresent {
			if baseValue == nil {
				result.Values.Base = ""
			} else if baseString, isString := baseValue.(string); isString {
				if IsAbsoluteIri(baseString) {
					result.Values.Base = baseString
				} else {
					baseURI := result.Values.Base
					if !IsAbsoluteIri(baseURI) {
						return nil, NewJsonLdError(InvalidBaseIRI, baseURI)
					}
					result.Values.Base = Resolve(baseURI, baseString)
				}
			} else {
				return nil, NewJsonLdError(InvalidBaseIRI, "the value of @base in a @context must be a string or null")
			}
		}

		// handle @language
		if languageValue, languagePresent := contextMap["@language"]; languagePresent {
			if languageValue == nil {
				result.Values.HasLanguage = false
				result.Values.Language = ""
			} else if languageString, isString := languageValue.(string); isString {
				result.Values.HasLanguage = true
				result.Values.Language = c.shared.lower(languageString)
			} else {
				return nil, NewJsonLdError(InvalidDefaultLanguage, languageValue)
			}
		}

		// handle @direction
		if directionValue, directionPresent := contextMap["@direction"]; directionPresent {
			if directionValue == nil {
				result.Values.Direction = ""
			} else if directionString, isString := directionValue.(string); isString {
				if directionString == "rtl" || directionString == "ltr" {
					result.Values.Direction = strings.ToLower(directionString)
				} else {
					return nil, NewJsonLdError(InvalidBaseDirection, directionValue)
				}
			} else {
				return nil, NewJsonLdError(InvalidBaseDirection, directionValue)
			}
		}

		// 3.7
		// TODO: check JS implementation. This structure is populated with a lot more values
		defined := make(map[string]bool)

		// handle @propagate
		// note: we've already extracted it, here we just do error checking
		if propagateValue, propagatePresent := contextMap["@propagate"]; propagatePresent {
			if c.processingMode(1.0) {
				return nil, NewJsonLdError(InvalidContextEntry,
					fmt.Sprintf("@propagate not compatible with %s", c.Values.processingMode))
			}
			if _, isBool := propagateValue.(bool); isBool {
				defined["@propagate"] = true
			} else {
				return nil, NewJsonLdError(InvalidPropagateValue, "@propagate value must be a boolean")
			}
		}

		if vocabValue, vocabPresent := contextMap["@vocab"]; vocabPresent {
			if vocabValue == nil {
				result.Values.Vocab = nil
			} else if vocabString, isString := vocabValue.(string); isString {
				if !IsAbsoluteIri(vocabString) && c.processingMode(1.0) {
					return nil, NewJsonLdError(InvalidVocabMapping, "@vocab must be an absolute IRI in 1.0 mode")
				}
				expandedVocab, err := result.ExpandIri(vocabString, true, true, nil, nil)
				if err != nil {
					return nil, err
				}
				result.Values.Vocab = &expandedVocab
			} else {
				return nil, NewJsonLdError(InvalidVocabMapping, "@vocab must be a string or null")
			}
		}

		// handle @protected; determine whether this sub-context is declaring
		// all its terms to be "protected" (exceptions can be made on a
		// per-definition basis)
		if protectedVal, protectedPresent := contextMap["@protected"]; protectedPresent {
			protectedBool, isBool := protectedVal.(bool)
			if !isBool {
				return nil, NewJsonLdError(InvalidProtectedValue, "@protected must be a boolean")
			}
			defined["@protected"] = protectedBool
		} else if protected {
			defined["@protected"] = true
		}

		// The entries of a JSON object have no order and Go maps change
		// theirs between runs. Defining the terms in sorted order makes the
		// error reported for a context with several errors the same on
		// every run.
		keys := make([]string, 0, len(contextMap))
		for key := range contextMap {
			keys = append(keys, key)
		}
		sort.Strings(keys)

		result.termBaseURL = baseURL
		result.overrideProtected = overrideProtected
		for _, key := range keys {
			if _, skip := nonTermDefKeys[key]; !skip {
				if err := result.createTermDefinition(contextMap, key, defined, overrideProtected); err != nil {
					return nil, err
				}
			}
		}
		result.overrideProtected = false
		// §4.2.2 step 21 validates a scoped context against the active
		// context at the time the term is defined, which depends on the
		// order of the entries. Go maps have no order, so the scoped
		// contexts are validated once all terms of this context exist; the
		// result is then the same on every run.
		for _, key := range keys {
			if _, skip := nonTermDefKeys[key]; skip || !definesTerm(key, contextMap[key]) {
				continue
			}
			if err := result.validateScopedContext(contextMap[key], baseURL, remote); err != nil {
				return nil, err
			}
		}
	}

	return result, nil
}

// CompactValue performs value compaction on an object with @value or @id as the only property.
// See https://www.w3.org/TR/2019/CR-json-ld11-api-20191212/#value-compaction
func (c *Context) CompactValue(activeProperty string, value map[string]interface{}) (interface{}, error) {
	compacted, err := c.compactValue(activeProperty, value)
	if literal, isLiteral := compacted.(jsonLiteral); isLiteral {
		return CloneDocument(literal.value), err
	}
	return compacted, err
}

// compactValue is CompactValue, with the value of a JSON literal that becomes
// the whole result held in a jsonLiteral.
func (c *Context) compactValue(activeProperty string, value map[string]interface{}) (interface{}, error) {

	// 1
	var result interface{} = value

	// 2
	language := c.GetLanguageMapping(activeProperty)

	// 3
	direction := c.GetDirectionMapping(activeProperty)

	isIndexContainer := c.HasContainerMapping(activeProperty, "@index")
	// whether or not the value has an @index that must be preserved
	_, hasIndex := value["@index"]
	idVal, hasID := value["@id"]
	typeVal, hasType := value["@type"]
	//preserveIndex := hasIndex && !isIndexContainer

	idOrIndex := true
	for k := range value {
		if k != "@id" && k != "@index" {
			idOrIndex = false
			break
		}
	}

	propType := ""
	if td := c.GetTermDefinition(activeProperty); td != nil {
		propType = td.Type
	}

	languageVal := ""
	if s := value["@language"]; s != nil {
		languageVal = s.(string)
	}

	directionVal := ""
	if s := value["@direction"]; s != nil {
		directionVal = s.(string)
	}

	var err error

	if hasID && idOrIndex { // 4
		if idVal == nil {
			// A keyword-like @id expands to null (§5.2.2 step 2). IRI
			// compacting null gives null (§6.2.2 step 1) for @id and @vocab
			// mappings; otherwise step 9 keeps the node reference.
			if propType == "@id" || propType == "@vocab" {
				return nil, nil
			}
			result = value
		} else if propType == "@id" { // 4.1
			result, err = c.CompactIri(idVal.(string), nil, false, false)
			if err != nil {
				return nil, err
			}
		} else if propType == "@vocab" { // 4.2
			result, err = c.CompactIri(idVal.(string), nil, true, false)
			if err != nil {
				return nil, err
			}
		} else {
			compactedID, err := c.CompactIri("@id", nil, true, false)
			if err != nil {
				return nil, err
			}
			compactedValue, err := c.CompactIri(idVal.(string), nil, false, false)
			if err != nil {
				return nil, err
			}
			result = map[string]interface{}{
				compactedID: compactedValue,
			}
		}
	} else if hasType && typeVal == propType { // 5
		if typeVal == "@json" {
			// Step 11 compacts the keys of any map, and names no exception for
			// a JSON literal (w3c/json-ld-api issue 653). JSON-LD 1.1 §4.2.2
			// has a processor not interpret the literal, so its keys stay.
			return jsonLiteral{value["@value"]}, nil
		}
		// compact common datatype
		result = value["@value"]
	} else if propType == "@none" || (hasType && typeVal != propType) { // 6
		// use original expanded value
		result = value
	} else if _, isString := value["@value"].(string); !isString && ((hasIndex && isIndexContainer) || !hasIndex) { // 7   // && hasIndex && isIndexContainer
		result = value["@value"]
		//if hasIndex && isIndexContainer {
		//	result = value["@value"]
		//}
	} else if (languageVal == language) && directionVal == direction { // 8
		// compact language and direction
		if (hasIndex && isIndexContainer) || !hasIndex {
			result = value["@value"]

			return result, nil
		}
	}

	resultMap, isMap := result.(map[string]interface{})
	if isMap && resultMap["@type"] != nil && value["@type"] != "@json" { // 6.1

		// create a copy of result (because it can be the same map as 'value'
		newMap := make(map[string]interface{}, len(resultMap))
		for k, v := range resultMap {
			newMap[k] = v
		}

		// compact values of @type
		if tt, isArray := newMap["@type"].([]interface{}); isArray {
			newTT := make([]interface{}, len(tt))
			for i, t := range tt {
				newTT[i], err = c.CompactIri(t.(string), nil, true, false)
				if err != nil {
					return nil, err
				}
			}
			newMap["@type"] = newTT
		} else {
			newMap["@type"], err = c.CompactIri(newMap["@type"].(string), nil, true, false)
			if err != nil {
				return nil, err
			}
		}

		result = newMap
	}

	// 9
	resultMap, isMap = result.(map[string]interface{})
	if isMap {
		newMap := make(map[string]interface{}, len(resultMap))
		for k, v := range resultMap {
			if k == "@index" && !(hasIndex && !isIndexContainer) {
				//// don't preserve @index
				continue
			}
			keyAlias, err := c.CompactIri(k, nil, true, false)
			if err != nil {
				return nil, err
			}
			newMap[keyAlias] = v
		}

		result = newMap
	}

	return result, nil
}

// processingMode returns true if the given version is compatible with the current processing mode
func (c *Context) processingMode(version float64) bool {
	mode := c.Values.processingMode
	if version >= 1.1 {
		if mode != "" {
			return mode >= fmt.Sprintf("json-ld-%v", version)
		} else {
			return false
		}
	} else {
		if mode != "" {
			return mode == JsonLd_1_0
		} else {
			return true
		}
	}
}

// createTermDefinition creates a term definition in the active context
// for a term being processed in a local context as described in
// http://www.w3.org/TR/json-ld-api/#create-term-definition
func (c *Context) createTermDefinition(context map[string]interface{}, term string,
	defined map[string]bool, overrideProtected bool) error {

	if definedValue, inDefined := defined[term]; inDefined {
		if definedValue {
			return nil
		}
		return NewJsonLdError(CyclicIRIMapping, term)
	}

	// 2)
	if term == "" {
		return NewJsonLdError(InvalidTermDefinition, "the empty string cannot be a term")
	}

	defined[term] = false

	value := context[term]
	mapValue, isMap := value.(map[string]interface{})

	// 4) and 5) come before the value is checked, so a keyword defined as
	// null or as a non-map is a keyword redefinition. @type may only take a
	// map holding @container: @set, @protected or both; an empty map is not one.
	if IsKeyword(term) {
		var hasAllowedKeysOnly = true
		for k := range mapValue {
			if k != "@container" && k != "@protected" {
				hasAllowedKeysOnly = false
				break
			}
		}
		containerVal, hasContainer := mapValue["@container"]
		isSet := isMap && len(mapValue) > 0 && (!hasContainer || containerVal == "@set")
		if c.processingMode(1.1) && term == "@type" && hasAllowedKeysOnly && isSet {
			// this is the only case were redefining a keyword is allowed
		} else {
			return NewJsonLdError(KeywordRedefinition, term)
		}
	} else if ignoredKeywordPattern.MatchString(term) {
		//log.Printf("Terms beginning with '@' are reserved for future use and ignored: %s.", term)
		return nil
	}

	// 7) and 14.1: a null value is {"@id": null}. A term whose IRI mapping is
	// null goes through the same entry checks; only steps 13 and 14 differ.
	nullID := false
	if value == nil {
		mapValue = map[string]interface{}{"@id": nil}
		isMap = true
		nullID = true
	} else if idValue, hasID := mapValue["@id"]; isMap && hasID && idValue == nil {
		nullID = true
	}

	simpleTerm := false
	if _, isString := value.(string); isString {
		mapValue = map[string]interface{}{"@id": value}
		simpleTerm = true
		isMap = true
	}

	if !isMap {
		return NewJsonLdError(InvalidTermDefinition, value)
	}

	// keep reference to previous mapping for potential `@protected` check
	prevDefinition, _ := c.termDefinition(term)

	c.removeTermDefinition(term)

	// casting the value so it doesn't have to be done below everytime
	val := mapValue

	// 9) create a new term definition
	var definition = &TermDefinition{}

	// make sure term definition only has expected keywords
	validKeys := map[string]bool{
		"@container": true,
		"@id":        true,
		"@language":  true,
		"@reverse":   true,
		"@type":      true,
	}
	if c.processingMode(1.1) {
		validKeys["@context"] = true
		validKeys["@direction"] = true
		validKeys["@index"] = true
		validKeys["@nest"] = true
		validKeys["@prefix"] = true
		validKeys["@protected"] = true
	}
	for _, k := range GetOrderedKeys(val) {
		if _, isValid := validKeys[k]; !isValid {
			return NewJsonLdError(InvalidTermDefinition, fmt.Sprintf("a term definition must not contain %s", k))
		}
	}

	colIndex := strings.Index(term, ":")
	termHasColon := colIndex > 0

	definition.Reverse = false

	// 11)
	if reverseValue, present := val["@reverse"]; present {
		if _, idPresent := val["@id"]; idPresent {
			return NewJsonLdError(InvalidReverseProperty, "an @reverse term definition must not contain @id.")
		}
		if _, nestPresent := val["@nest"]; nestPresent {
			return NewJsonLdError(InvalidReverseProperty, "an @reverse term definition must not contain @nest.")
		}
		reverseStr, isString := reverseValue.(string)
		if !isString {
			return NewJsonLdError(InvalidIRIMapping,
				fmt.Sprintf("expected string for @reverse value. got %v", reverseValue))
		}
		// §4.2.2: a keyword-like @reverse leaves the term undefined, checked
		// before IRI expansion turns it into null.
		if ignoredKeywordPattern.MatchString(reverseStr) {
			return c.ignoreTermDefinition(term, prevDefinition, defined, reverseStr)
		}
		id, err := c.ExpandIri(reverseStr, false, true, context, defined)
		if err != nil {
			return err
		}
		if !IsAbsoluteIri(id) {
			return NewJsonLdError(InvalidIRIMapping, fmt.Sprintf(
				"@context @reverse value must be an absolute IRI or a blank node identifier, got %s", id))
		}

		definition.ID = id
		definition.Reverse = true
	} else if idValue, hasID := val["@id"]; hasID && !nullID { // 13)
		idStr, isString := idValue.(string)
		if !isString {
			return NewJsonLdError(InvalidIRIMapping, "expected value of @id to be a string")
		}

		if term != idStr {

			if !IsKeyword(idStr) && ignoredKeywordPattern.MatchString(idStr) {
				return c.ignoreTermDefinition(term, prevDefinition, defined, idStr)
			}

			res, err := c.ExpandIri(idStr, false, true, context, defined)
			if err != nil {
				return err
			}
			if IsKeyword(res) || IsAbsoluteIri(res) {
				if res == "@context" {
					return NewJsonLdError(InvalidKeywordAlias, "cannot alias @context")
				}
				definition.ID = res

				if iriLikeTermPattern.MatchString(term) {
					defined[term] = true
					termIRI, err := c.ExpandIri(term, false, true, context, defined)
					if err != nil {
						return err
					}
					if termIRI != res {
						return NewJsonLdError(InvalidIRIMapping,
							fmt.Sprintf("term %s expands to %s, not %s", term, res, termIRI),
						)
					}
					// Still being defined: its @type and other entries come next.
					defined[term] = false
				}

				// NOTE: definition["_prefix"] is implemented in Python and JS libraries as follows:
				//
				// definition["_prefix"] = !termHasColon && regexExp.MatchString(res) && (simpleTerm || c.processingMode(1.0))
				//
				// but the test https://json-ld.org/test-suite/tests/compact-manifest.jsonld#t0038 fails. TODO investigate

				termHasSuffix := false
				if len(res) > 0 {
					switch res[len(res)-1] {
					case ':', '/', '?', '#', '[', ']', '@':
						termHasSuffix = true
					default:
						termHasSuffix = false
					}
				}

				prefix := !termHasColon && termHasSuffix && (simpleTerm || c.processingMode(1.0))
				definition.Prefix = &prefix
			} else {
				return NewJsonLdError(InvalidIRIMapping,
					"resulting IRI mapping should be a keyword, absolute IRI or blank node")
			}
		}
		// 14)
	}

	if definition.ID == "" && !nullID {
		if termHasColon {
			prefix := term[0:colIndex]
			if _, containsPrefix := context[prefix]; containsPrefix {
				if err := c.createTermDefinition(context, prefix, defined, overrideProtected); err != nil {
					return err
				}
			}
			// A prefix set to null has no IRI mapping to concatenate, so
			// the term is an IRI, as IRI expansion would read it.
			if termDef, _ := c.termDefinition(prefix); termDef != nil {
				suffix := term[colIndex+1:]
				definition.ID = termDef.ID + suffix
			} else {
				definition.ID = term
			}
			// 15)
		} else if term == "@type" {
			// 16) whatever entries the definition holds, before @vocab is tried.
			definition.ID = "@type"
		} else if vocabValue := c.Values.Vocab; vocabValue != nil {
			definition.ID = *vocabValue + term
		} else {
			return NewJsonLdError(InvalidIRIMapping, "relative term definition without vocab mapping")
		}
	}

	// handle term protection
	// 11) a term's own @protected overrides the context-wide flag.
	protectTerm := defined["@protected"]
	if valProtected, protectedFound := mapValue["@protected"]; protectedFound {
		protectedBool, isBool := valProtected.(bool)
		if !isBool {
			return NewJsonLdError(InvalidProtectedValue, "@protected must be a boolean")
		}
		protectTerm = protectedBool
	}
	if protectTerm {
		c.Protected[term] = true
		definition.Protected = true
	}

	// 10)
	if typeValue, present := val["@type"]; present {
		typeStr, isString := typeValue.(string)
		if !isString {
			return NewJsonLdError(InvalidTypeMapping, typeValue)
		}
		if (typeStr == "@json" || typeStr == "@none") && c.processingMode(1.0) {
			return NewJsonLdError(InvalidTypeMapping,
				fmt.Sprintf("unknown mapping for @type: %s on term %s", typeStr, term))
		}
		if typeStr != "@id" && typeStr != "@vocab" && typeStr != "@json" && typeStr != "@none" {
			// expand @type to full IRI
			var err error
			typeStr, err = c.ExpandIri(typeStr, false, true, context, defined)
			if err != nil {
				var ldErr *JsonLdError
				if ok := errors.As(err, &ldErr); !ok || ldErr.Code != InvalidIRIMapping {
					return err
				}
				return NewJsonLdError(InvalidTypeMapping, typeStr)
			}
			if !IsAbsoluteIri(typeStr) {
				return NewJsonLdError(InvalidTypeMapping, "an @context @type value must be an absolute IRI")
			}
			if strings.HasPrefix(typeStr, "_:") {
				return NewJsonLdError(InvalidTypeMapping, "an @context @type values must be an IRI, not a blank node identifier")
			}
		}

		// add @type to mapping
		definition.Type = typeStr
	}

	// 16)
	if containerVal, hasContainer := val["@container"]; hasContainer {
		containerArray, isArray := containerVal.([]interface{})
		var container []string
		containerValueMap := make(map[string]bool)
		if isArray {
			if len(containerArray) == 0 {
				return NewJsonLdError(InvalidContainerMapping, "@container must not be an empty array")
			}
			container = make([]string, 0)
			for _, c := range containerArray {
				cs, isString := c.(string)
				if !isString {
					return NewJsonLdError(InvalidContainerMapping, fmt.Sprintf("@container values must be strings: %v", c))
				}
				container = append(container, cs)
				containerValueMap[cs] = true
			}
		} else if cs, isString := containerVal.(string); isString {
			container = []string{cs}
			containerValueMap[cs] = true
		} else {
			return NewJsonLdError(InvalidContainerMapping, fmt.Sprintf("@container must be a string or an array of strings: %v", containerVal))
		}

		validContainers := map[string]bool{
			"@list":     true,
			"@set":      true,
			"@index":    true,
			"@language": true,
		}
		if c.processingMode(1.1) {
			validContainers["@graph"] = true
			validContainers["@id"] = true
			validContainers["@type"] = true

			// check container length

			if _, hasList := containerValueMap["@list"]; hasList && len(container) != 1 {
				return NewJsonLdError(InvalidContainerMapping,
					"@context @container with @graph must have no other values other than @id, @index, and @set")
			}

			if _, hasGraph := containerValueMap["@graph"]; hasGraph {
				validKeys := map[string]bool{
					"@graph": true,
					"@id":    true,
					"@index": true,
					"@set":   true,
				}
				for key := range containerValueMap {
					if _, found := validKeys[key]; !found {
						return NewJsonLdError(InvalidContainerMapping,
							"@context @container with @list must have no other values.")
					}
				}
			} else {
				maxLen := 1
				if _, hasSet := containerValueMap["@set"]; hasSet {
					maxLen = 2
				}
				if len(container) > maxLen {
					return NewJsonLdError(InvalidContainerMapping, "@set can only be combined with one more type")
				}
			}

			if _, hasType := containerValueMap["@type"]; hasType {
				// if mapping does not have an @type, set it to @id
				if definition.Type == "" {
					definition.Type = "@id"
				}

				if definition.Type != "@id" && definition.Type != "@vocab" {
					return NewJsonLdError(InvalidTypeMapping,
						"container: @type requires @type to be @id or @vocab")
				}
			}
		} else {
			// json-ld-1.0
			if _, isString := containerVal.(string); !isString {
				return NewJsonLdError(InvalidContainerMapping, "@container must be a string")
			}
		}

		// check against valid containers
		for _, v := range container {
			if _, isValidContainer := validContainers[v]; !isValidContainer {
				allowedValues := make([]string, 0)
				for k := range validContainers {
					allowedValues = append(allowedValues, k)
				}
				sort.Strings(allowedValues)
				return NewJsonLdError(InvalidContainerMapping, fmt.Sprintf(
					"@context @container value must be one of the following: %q", allowedValues))
			}
		}

		// @set not allowed with @list
		_, hasSet := containerValueMap["@set"]
		_, hasList := containerValueMap["@list"]
		if hasSet && hasList {
			return NewJsonLdError(InvalidContainerMapping, "@set not allowed with @list")
		}

		if definition.Reverse {

			for key := range containerValueMap {
				if key != "@index" && key != "@set" {
					return NewJsonLdError(InvalidReverseProperty,
						"@context @container value for an @reverse type definition must be @index or @set")
				}
			}
		}

		definition.Container = container
	}

	// property indexing
	if indexVal, hasIndex := val["@index"]; hasIndex {
		_, hasContainer := val["@container"]
		tdHasContainer := definition.Container != nil
		if !hasContainer || !tdHasContainer {
			return NewJsonLdError(InvalidTermDefinition,
				fmt.Sprintf("@index without @index in @container: %s on term %s", indexVal, term))
		}
		indexStr, isString := indexVal.(string)
		if !isString || strings.HasPrefix(indexStr, "@") {
			return NewJsonLdError(InvalidTermDefinition,
				fmt.Sprintf("@index must expand to an IRI: %s on term %s", indexVal, term))
		}
		definition.Index = indexStr
	}

	// scoped contexts
	if ctxVal, hasCtx := val["@context"]; hasCtx {
		// JSON-LD 1.1 API §4.2.2 keeps the base URL with the
		// scoped context so it resolves where it was defined.
		definition.Context = ctxVal
		definition.HasContext = true
		definition.BaseURL = c.termBaseURL
	}

	// 17)
	_, hasType := val["@type"]
	if languageVal, hasLanguage := val["@language"]; hasLanguage && !hasType {
		if language, isString := languageVal.(string); isString {
			s := c.shared.lower(language)
			definition.Language = &s
			definition.HasLanguage = true
		} else if languageVal == nil {
			definition.Language = nil
			definition.HasLanguage = true
		} else {
			return NewJsonLdError(InvalidLanguageMapping, "@language must be a string or null")
		}
	}

	// term may be used as prefix
	if prefixVal, hasPrefix := val["@prefix"]; hasPrefix {
		if invalidPrefixPattern.MatchString(term) {
			return NewJsonLdError(InvalidTermDefinition, "@prefix used on compact or relative IRI term")
		}
		prefix, isBool := prefixVal.(bool)
		if !isBool {
			return NewJsonLdError(InvalidPrefixValue, "@context value for @prefix must be boolean")
		}
		if IsKeyword(definition.ID) {
			return NewJsonLdError(InvalidTermDefinition, "keywords may not be used as prefixes")
		}
		definition.Prefix = &prefix
	}

	// handle direction
	if directionVal, hasDirection := val["@direction"]; hasDirection {
		if dir, isString := directionVal.(string); isString {
			s := strings.ToLower(dir)
			definition.Direction = &s
			definition.HasDirection = true
		} else if directionVal == nil {
			definition.Direction = nil
			definition.HasDirection = true
		} else {
			return NewJsonLdError(InvalidBaseDirection,
				fmt.Sprintf("direction must be null, 'ltr', or 'rtl', was %s on term %s", directionVal, term))
		}
	}

	// nesting
	if nestVal, hasNest := val["@nest"]; hasNest {
		nest, isString := nestVal.(string)
		if !isString || (nest != "@nest" && nest[0] == '@') {
			return NewJsonLdError(InvalidNestValue,
				"@context @nest value must be a string which is not a keyword other than @nest")
		}
		definition.Nest = nest
	}

	if nullID {
		return c.defineNullTerm(term, mapValue, prevDefinition, defined, overrideProtected)
	}

	// disallow aliasing @context and @preserve
	if id := definition.ID; id == "@context" || id == "@preserve" {
		return NewJsonLdError(InvalidKeywordAlias, "@context and @preserve cannot be aliased")
	}

	// Check for overriding protected terms. A protected null mapping
	// differs from any definition with an IRI mapping.
	if c.isProtectedNull(term) && !overrideProtected {
		return NewJsonLdError(ProtectedTermRedefinition, "invalid JSON-LD syntax; tried to redefine a protected term")
	}
	c.clearProtectedNull(term)
	if prevDefinition != nil {
		if protectedVal := prevDefinition.Protected; protectedVal && !overrideProtected {
			// force new term to continue to be protected and see if the mappings would be equal
			c.Protected[term] = true
			definition.Protected = true
			if !DeepCompareTermDef(prevDefinition, definition, false) {
				return NewJsonLdError(ProtectedTermRedefinition, "invalid JSON-LD syntax; tried to redefine a protected term")
			}
			// §4.2.2: an identical redefinition keeps the previous
			// definition, so its scoped context keeps its base URL.
			definition = prevDefinition
		}
	}

	// 18) §4.2.2 step 27: the term counts as defined only now, so a
	// dependency met while processing its @type, @container or other
	// entries is a cyclic IRI mapping whichever term the loop starts from.
	c.setTermDefinition(term, definition)
	defined[term] = true

	return nil
}

// defineNullTerm stores a term whose IRI mapping is null (JSON-LD 1.1 API
// §4.2.2 step 14.1). The term stays nil in TermDefinitions, so its protection
// is kept in protectedNull for the step 27 check on a later redefinition.
func (c *Context) defineNullTerm(term string, mapValue map[string]interface{}, prev *TermDefinition,
	defined map[string]bool, overrideProtected bool) error {
	protectTerm := defined["@protected"]
	if valProtected, protectedFound := mapValue["@protected"]; protectedFound {
		protectedBool, isBool := valProtected.(bool)
		if !isBool {
			return NewJsonLdError(InvalidProtectedValue, "@protected must be a boolean")
		}
		protectTerm = protectedBool
	}

	if !overrideProtected {
		if prev != nil && prev.Protected {
			return NewJsonLdError(ProtectedTermRedefinition, "invalid JSON-LD syntax; tried to redefine a protected term")
		}
		// An identical redefinition keeps the term protected.
		protectTerm = protectTerm || c.isProtectedNull(term)
	}

	c.setTermDefinition(term, nil)
	if protectTerm {
		if c.protectedNull == nil {
			c.protectedNull = make(map[string]bool)
		}
		c.protectedNull[term] = true
		c.Protected[term] = true
	} else {
		c.clearProtectedNull(term)
	}
	defined[term] = true
	return nil
}

// definesTerm reports whether createTermDefinition defines term from value,
// rather than ignoring it for a keyword-like term, @id or @reverse
// (§4.2.2 steps 5, 13.3 and 14.2.2), which return before step 21.
func definesTerm(term string, value interface{}) bool {
	if ignoredKeywordPattern.MatchString(term) {
		return false
	}
	termMap, _ := value.(map[string]interface{})
	if rev, isString := termMap["@reverse"].(string); isString && ignoredKeywordPattern.MatchString(rev) {
		return false
	}
	if id, isString := termMap["@id"].(string); isString && id != term && keywordLike(id) {
		return false
	}
	return true
}

// ignoreTermDefinition ends a term definition whose @id or @reverse is
// keyword-like (§4.2.2 steps 13.3 and 14.2.2). The term keeps its previous
// definition, as jsonld.js does: step 6 removed it, and returning without it
// would let a later context redefine a protected term past step 27.
func (c *Context) ignoreTermDefinition(term string, prev *TermDefinition, defined map[string]bool, iri string) error {
	if err := c.rejectKeywordLike(InvalidIRIMapping, iri); err != nil {
		return err
	}
	if prev != nil {
		c.setTermDefinition(term, prev)
	}
	defined[term] = true
	return nil
}

// RevertToPreviousContext reverts any type-scoped context in this active context to the previous context.
// It returns the previous context itself, not a copy: a context is not changed
// once built (parse works on a clone), and a copy would cost the number of
// terms for every node the revert applies to. Callers must not modify the
// result.
func (c *Context) RevertToPreviousContext() *Context {
	if c.previousContext == nil {
		return c
	}
	return c.previousContext
}

// rejectKeywordLike returns an error in safe mode, where a keyword-like IRI
// must not turn into null without the caller knowing; otherwise nil.
func (c *Context) rejectKeywordLike(code ErrorCode, iri string) error {
	if c.options != nil && c.options.SafeMode {
		return NewJsonLdError(code, fmt.Sprintf("keyword-like IRI %q expands to null", iri))
	}
	return nil
}

// keywordLike reports whether s has the form of a keyword without being one.
// JSON-LD 1.1 API §5.2.2 step 2 expands such an IRI to null.
func keywordLike(s string) bool {
	return !IsKeyword(s) && ignoredKeywordPattern.MatchString(s)
}

// ExpandIri expands a string value to a full IRI.
//
// The string may be a term, a prefix, a relative IRI, or an absolute IRI.
// The associated absolute IRI will be returned.
//
// value: the string value to expand.
// relative: true to resolve IRIs against the base IRI, false not to.
// vocab: true to concatenate after @vocab, false not to.
// context: the local context being processed (only given if called during context processing).
// defined: a map for tracking cycles in context definitions (only given if called during context processing).
func (c *Context) ExpandIri(value string, relative bool, vocab bool, context map[string]interface{},
	defined map[string]bool) (string, error) {
	// 1)
	if IsKeyword(value) {
		return value, nil
	}

	if keywordLike(value) {
		return "", nil
	}

	// 2)
	if context != nil {
		if _, containsKey := context[value]; containsKey && !defined[value] {
			if err := c.createTermDefinition(context, value, defined, c.overrideProtected); err != nil {
				return "", err
			}
		}
	}
	// 3)
	if termDef, hasTermDef := c.termDefinition(value); vocab && hasTermDef {
		if termDef != nil {
			return termDef.ID, nil
		}

		return "", nil
	}

	// 4)
	// check if value contains a colon (`:`) anywhere but as the first character
	colIndex := strings.Index(value, ":")
	if colIndex > 0 {
		// 4.1)
		prefix := value[0:colIndex]
		suffix := value[colIndex+1:]
		// 4.2)
		if prefix == "_" || strings.HasPrefix(suffix, "//") {
			return value, nil
		}
		// 4.3)
		if context != nil {
			if _, containsPrefix := context[prefix]; containsPrefix && !defined[prefix] {
				if err := c.createTermDefinition(context, prefix, defined, c.overrideProtected); err != nil {
					return "", err
				}
			}
		}
		// 4.4)
		// If active context contains a term definition for prefix, return the result of concatenating
		// the IRI mapping associated with prefix and suffix.
		termDef, _ := c.termDefinition(prefix)
		if termDef != nil && termDef.ID != "" && termDef.Prefix != nil && *termDef.Prefix {
			return c.shared.concat(termDef.ID, "", suffix), nil
		} else if IsAbsoluteIri(value) {
			// Otherwise, if the value has the form of an absolute IRI, return it
			return value, nil
		}
		// Otherwise, it is a relative IRI
	}

	// 5)
	if vocabValue := c.Values.Vocab; vocab && vocabValue != nil {
		return c.shared.concat(*vocabValue, "", value), nil
	} else if relative {
		// 6)
		return c.shared.resolve(c.Values.Base, value), nil
	} else if context != nil && IsRelativeIri(value) {
		return "", NewJsonLdError(InvalidIRIMapping, "not an absolute IRI: "+value)
	}
	// 7)
	return value, nil
}

// CompactIri compacts an IRI or keyword into a term or CURIE if it can be.
// If the IRI has an associated value it may be passed.
//
// iri: the IRI to compact.
// value: the value to check or None.
// relativeToVocab: true to compact using @vocab if available, false not to.
// reverse: true if a reverse property is being compacted, false if not.
//
// Returns the compacted term, prefix, keyword alias, or original IRI.
func (c *Context) CompactIri(iri string, value interface{}, relativeToVocab bool, reverse bool) (string, error) {
	if c.base != nil {
		return c.flat().CompactIri(iri, value, relativeToVocab, reverse)
	}
	// 1)
	if iri == "" {
		return "", nil
	}

	inverseCtx := c.GetInverse()

	// term is a keyword, force relativeToVocab to True
	if IsKeyword(iri) {
		// look for an alias
		if v, found := inverseCtx[iri]; found {
			if v, found = v.(map[string]interface{})["@none"]; found {
				if v, found = v.(map[string]interface{})["@type"]; found {
					if v, found = v.(map[string]interface{})["@none"]; found {
						return v.(string), nil
					}
				}
			}
		}
		relativeToVocab = true
	}

	// 2)
	if relativeToVocab {
		if _, containsIRI := inverseCtx[iri]; containsIRI {
			var defaultLanguage string
			langVal, hasLang := c.Values.Language, c.Values.HasLanguage
			if dir := c.Values.Direction; hasLang && dir != "" {
				defaultLanguage = c.shared.withDirection(langVal, dir)
			} else {
				if hasLang {
					defaultLanguage = langVal
				} else {
					defaultLanguage = "@none"
				}
			}

			// 2.2)

			// prefer @index if available in value
			containers := make([]string, 0)

			valueMap, isObject := value.(map[string]interface{})
			if isObject {

				_, hasIndex := valueMap["@index"]
				_, hasGraph := valueMap["@graph"]
				if hasIndex && !hasGraph {
					containers = append(containers, "@index", "@index@set")
				}

				// if value is a preserve object, use its value
				if pv, hasPreserve := valueMap["@preserve"]; hasPreserve {
					value = pv.([]interface{})[0]
					valueMap, isObject = value.(map[string]interface{})
				}
			}

			// prefer most specific container including @graph
			if IsGraph(value) {

				_, hasIndex := valueMap["@index"]
				_, hasID := valueMap["@id"]

				if hasIndex {
					containers = append(containers, "@graph@index", "@graph@index@set", "@index", "@index@set")
				}
				if hasID {
					containers = append(containers, "@graph@id", "@graph@id@set")
				}
				containers = append(containers, "@graph", "@graph@set", "@set")
				if !hasIndex {
					containers = append(containers, "@graph@index", "@graph@index@set", "@index", "@index@set")
				}
				if !hasID {
					containers = append(containers, "@graph@id", "@graph@id@set")
				}
			}

			// 2.3)

			// defaults for term selection based on type/language
			typeLanguage := "@language"
			typeLanguageValue := "@null"

			// 2.5)
			if reverse {
				typeLanguage = "@type"
				typeLanguageValue = "@reverse"
				containers = append(containers, "@set")
			} else if valueList, containsList := valueMap["@list"]; containsList {

				if _, containsIndex := valueMap["@index"]; !containsIndex {
					containers = append(containers, "@list")
				}

				list := valueList.([]interface{})

				var commonType string
				var commonLanguage string
				if len(list) == 0 {
					commonLanguage = defaultLanguage
					commonType = "@id"
				}

				for _, item := range list {
					// 2.6.4.1)
					itemLanguage := "@none"
					itemType := "@none"
					// 2.6.4.2)
					if IsValue(item) {
						// 2.6.4.2.1)
						itemMap := item.(map[string]interface{})
						dirVal, hasDir := itemMap["@direction"]
						langVal, hasLang := itemMap["@language"]
						if hasDir {
							if hasLang {
								itemLanguage = c.shared.withDirection(langVal, dirVal)
							} else {
								itemLanguage = fmt.Sprintf("_%s", dirVal)
							}
						} else if hasLang {
							itemLanguage = langVal.(string)
						} else if typeVal, hasType := itemMap["@type"]; hasType {
							if itemTypeStr, isString := typeVal.(string); isString {
								itemType = itemTypeStr
							}
						} else {
							itemLanguage = "@null"
						}
					} else {
						itemType = "@id"
					}

					if commonLanguage == "" {
						commonLanguage = itemLanguage
					} else if commonLanguage != itemLanguage && IsValue(item) {
						commonLanguage = "@none"
					}

					if commonType == "" {
						commonType = itemType
					} else if commonType != itemType {
						commonType = "@none"
					}

					if commonLanguage == "@none" && commonType == "@none" {
						break
					}
				}

				if commonLanguage == "" {
					commonLanguage = "@none"
				}

				if commonType == "" {
					commonType = "@none"
				}

				if commonType != "@none" {
					typeLanguage = "@type"
					typeLanguageValue = commonType
				} else {
					typeLanguageValue = commonLanguage
				}
			} else {
				// 2.7)
				// 2.7.1)
				if IsValue(value) {

					// 2.7.1.1)
					langVal, hasLang := valueMap["@language"]
					_, hasIndex := valueMap["@index"]
					if hasLang && !hasIndex {
						containers = append(containers, "@language", "@language@set")
						if dir, hasDir := valueMap["@direction"]; hasDir {
							typeLanguageValue = c.shared.withDirection(langVal, dir)
						} else {
							typeLanguageValue = langVal.(string)
						}
					} else if dir, hasDir := valueMap["@direction"]; hasDir && !hasIndex {
						typeLanguageValue = fmt.Sprintf("_%s", dir)
					} else if typeVal, hasType := valueMap["@type"]; hasType {
						// 2.7.1.2)
						typeLanguage = "@type"
						// a type that is no string, as expansion gives a value
						// under a @type container, matches the type of no term
						typeLanguageValue, _ = typeVal.(string)
					}
				} else {
					// 2.7.2)
					typeLanguage = "@type"
					typeLanguageValue = "@id"
					if isObject && !IsGraph(value) {
						containers = append(containers, "@id", "@id@set", "@type", "@set@type")
					}
				}
				// 2.7.3)
				containers = append(containers, "@set")
			}
			// 2.8)
			containers = append(containers, "@none")

			// an index map can be used to index values using @none, so add as
			// a low priority
			if isObject {
				if _, hasIndex := valueMap["@index"]; !hasIndex {
					containers = append(containers, "@index", "@index@set")
				}
			}

			// values without type or language can use @language map
			if IsValue(value) && len(value.(map[string]interface{})) == 1 {
				containers = append(containers, "@language", "@language@set")
			}

			// 2.9)
			if typeLanguageValue == "" {
				typeLanguageValue = "@null"
			}
			// 2.10)
			preferredValues := make([]string, 0)
			// 2.11)

			// 2.12)
			idVal, hasID := valueMap["@id"]
			if (typeLanguageValue == "@reverse" || typeLanguageValue == "@id") && isObject && hasID {

				if typeLanguageValue == "@reverse" {
					preferredValues = append(preferredValues, "@reverse")
				}

				// 2.12.1) A keyword-like @id expanded to null; IRI compacting
				// null gives null (§6.2.2 step 1), which no term maps to.
				idStr, isString := idVal.(string)
				result := ""
				if isString {
					var err error
					if result, err = c.CompactIri(idStr, nil, true, false); err != nil {
						return "", err
					}
				}
				resultVal, _ := c.termDefinition(result)
				check := false
				if isString && resultVal != nil {
					resultIDVal, hasResultID := resultVal.ID, resultVal.ID != ""
					check = hasResultID && idVal == resultIDVal
				}
				if check {
					preferredValues = append(preferredValues, "@vocab", "@id", "@none")
				} else {
					preferredValues = append(preferredValues, "@id", "@vocab", "@none")
				}
			} else {
				if valueList, containsList := valueMap["@list"]; containsList && valueList == nil {
					typeLanguage = "@any"
				}
				preferredValues = append(preferredValues, typeLanguageValue, "@none")
			}

			preferredValues = append(preferredValues, "@any")

			// if containers included `@language` and preferred_values includes something
			// of the form language-tag_direction, add just the _direction part, to select
			//terms that have that direction.
			for _, pv := range preferredValues {
				if direction := c.shared.directionOf(pv); direction != "" {
					preferredValues = append(preferredValues, direction)
				}
			}

			// 2.14)
			term := c.SelectTerm(iri, containers, typeLanguage, preferredValues)

			// 2.15)
			if term != "" {
				return term, nil
			}
		}

		// 3)
		if vocabVal := c.Values.Vocab; vocabVal != nil {
			// determine if vocab is a prefix of the iri
			vocab := *vocabVal
			// 3.1)
			if strings.HasPrefix(iri, vocab) && iri != vocab {
				// use suffix as relative iri if it is not a term in the
				// active context
				suffix := iri[len(vocab):]
				if _, hasSuffix := c.termDefinition(suffix); !hasSuffix {
					return suffix, nil
				}
			}
		}
	}

	// 4)
	compactIRI := ""

	// 5)
	index := c.prefixes()
	for i := longestPrefix(index, iri); i >= 0; i = index[i].parent {
		suffix := iri[len(index[i].iri):]
		for _, term := range index[i].terms {
			if compactIRI != "" && len(term)+1+len(suffix) > len(compactIRI) {
				break
			}
			// a CURIE is usable if:
			// 1. it has no mapping, OR
			// 2. value is null, which means we're not compacting an @value, AND
			//   the mapping matches the IRI
			curie := c.shared.concat(term, ":", suffix)
			mapping, isTerm := c.termDefinition(curie)
			if isTerm && (value != nil || mapping == nil || mapping.ID != iri) {
				continue
			}

			// select curie if it is shorter or the same length but lexicographically
			// less than the current choice
			if compactIRI == "" || CompareShortestLeast(curie, compactIRI) {
				compactIRI = curie
			}
			break // the terms after this one make a longer or greater curie
		}
	}

	if compactIRI != "" {
		return compactIRI, nil
	}

	// If iri could be confused with a compact IRI using a term in this context,
	// signal an error
	if term, _, hasColon := strings.Cut(iri, ":"); hasColon {
		if td, _ := c.termDefinition(term); td != nil && td.Prefix != nil && *td.Prefix {
			return "", NewJsonLdError(IRIConfusedWithPrefix, fmt.Sprintf("Absolute IRI %s confused with prefix %s", iri, term))
		}
	}

	// compact IRI relative to base
	if !relativeToVocab {
		rel := RemoveBase(c.Values.Base, iri)
		// A relative IRI in the form of a keyword would expand to null or to
		// the keyword (§5.2.2 steps 1-2), so it gets a "./" prefix (test
		// compact #t0111).
		if ignoredKeywordPattern.MatchString(rel) {
			rel = "./" + rel
		}
		return rel, nil
	}

	// return IRI as is
	return iri, nil
}

// GetPrefixes returns a map of potential RDF prefixes based on the JSON-LD Term Definitions
// in this context. No guarantees of the prefixes are given, beyond that it will not contain ":".
//
// onlyCommonPrefixes: If true, the result will not include "not so useful" prefixes, such as
// "term1": "http://example.com/term1", e.g. all IRIs will end with "/" or "#".
// If false, all potential prefixes are returned.
//
// Returns a map from prefix string to IRI string
func (c *Context) GetPrefixes(onlyCommonPrefixes bool) map[string]string {
	if c.base != nil {
		return c.flat().GetPrefixes(onlyCommonPrefixes)
	}
	prefixes := make(map[string]string)

	for term, termDefinition := range c.TermDefinitions {
		if strings.Contains(term, ":") || termDefinition == nil || termDefinition.ID == "" {
			continue
		}
		id := termDefinition.ID
		if strings.HasPrefix(term, "@") || strings.HasPrefix(id, "@") {
			continue
		}
		if !onlyCommonPrefixes || strings.HasSuffix(id, "/") || strings.HasSuffix(id, "#") {
			prefixes[term] = id
		}
	}

	return prefixes
}

// GetInverse generates an inverse context for use in the compaction algorithm,
// if not already generated for the given active context.
// See http://www.w3.org/TR/json-ld-api/#inverse-context-creation for further details.
func (c *Context) GetInverse() map[string]interface{} {
	if c.base != nil {
		return c.flat().GetInverse()
	}

	// lazily create inverse
	if c.inverse != nil {
		return c.inverse
	}

	// 1)
	c.inverse = make(map[string]interface{})

	// 2)
	defaultLanguage := "@none"
	if c.Values.HasLanguage {
		defaultLanguage = c.Values.Language
	}

	// create term selections for each mapping in the context, ordered by
	// shortest and then lexicographically least
	terms := GetKeys(c.TermDefinitions)
	sort.Sort(ShortestLeast(terms))

	for _, term := range terms {
		definition, _ := c.termDefinition(term)
		// 3.1)
		if definition == nil {
			continue
		}

		// 3.2)
		var containerJoin string // this implementation was adapted from pyLD
		if definition.Container == nil {
			containerJoin = "@none" // see Ruby, as_set?
		} else {
			container := definition.Container
			strList := make([]string, len(container))
			copy(strList, container)
			sort.Strings(strList)
			containerJoin = strings.Join(strList, "")
		}

		// 3.3)
		iri := definition.ID

		// 3.4 + 3.5)
		var containerMap map[string]interface{}
		containerMapVal, present := c.inverse[iri]
		if !present {
			containerMap = make(map[string]interface{})
			c.inverse[iri] = containerMap
		} else {
			containerMap = containerMapVal.(map[string]interface{})
		}

		// §6.2.2 offers a literal, or a list of them, a term of type @json with
		// an @index container too. Expansion reads a map under such a term as the
		// literal (§5.1.2 step 13.6), so the value would come back as another one.
		if definition.Type == "@json" && slices.Contains(definition.Container, "@index") {
			continue
		}

		// 3.6 + 3.7)
		var typeLanguageMap map[string]interface{}
		typeLanguageMapVal, present := containerMap[containerJoin]
		if !present {
			typeLanguageMap = make(map[string]interface{})
			typeLanguageMap["@language"] = make(map[string]interface{})
			typeLanguageMap["@type"] = make(map[string]interface{})
			typeLanguageMap["@any"] = map[string]interface{}{
				"@none": term,
			}
			containerMap[containerJoin] = typeLanguageMap
		} else {
			typeLanguageMap = typeLanguageMapVal.(map[string]interface{})
		}

		langVal, hasLang := definition.Language, definition.HasLanguage
		dirVal, hasDir := definition.Direction, definition.HasDirection
		typeVal := definition.Type

		// 3.8)
		if definition.Reverse {
			typeMap := typeLanguageMap["@type"].(map[string]interface{})
			if _, hasValue := typeMap["@reverse"]; !hasValue {
				typeMap["@reverse"] = term
			}
		} else if typeVal == "@none" {
			typeMap := typeLanguageMap["@type"].(map[string]interface{})
			if _, hasAny := typeMap["@any"]; !hasAny {
				typeMap["@any"] = term
			}
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			if _, hasAny := languageMap["@any"]; !hasAny {
				languageMap["@any"] = term
			}
			anyMap := typeLanguageMap["@any"].(map[string]interface{})
			if _, hasAny := anyMap["@any"]; !hasAny {
				anyMap["@any"] = term
			}
		} else if typeVal != "" {
			typeMap := typeLanguageMap["@type"].(map[string]interface{})
			if _, hasValue := typeMap[typeVal]; !hasValue {
				typeMap[typeVal] = term
			}
		} else if hasLang && hasDir {
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			langDir := "@null"

			if langVal != nil && dirVal != nil {
				langDir = c.shared.withDirection(*langVal, *dirVal)
			} else if langVal != nil {
				langDir = *langVal
			} else if dirVal != nil {
				langDir = "_" + *dirVal
			}
			if _, hasLang := languageMap[langDir]; !hasLang {
				languageMap[langDir] = term
			}
		} else if hasLang {
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			language := "@null"
			if langVal != nil {
				language = *langVal
			}
			if _, hasLang := languageMap[language]; !hasLang {
				languageMap[language] = term
			}
		} else if hasDir {
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			dir := "@none"
			if dirVal != nil {
				dir = "_" + *dirVal
			}
			if _, hasLang := languageMap[dir]; !hasLang {
				languageMap[dir] = term
			}
		} else if defDir := c.Values.Direction; defDir != "" {
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			typeMap := typeLanguageMap["@type"].(map[string]interface{})
			var langDir string
			if hasLang {
				// does this ever happen? There is a check above for hasLang
				langDir = fmt.Sprintf("%s_%s", *langVal, defDir)
			} else {
				langDir = "_" + defDir
			}
			if _, hasLang := languageMap[langDir]; !hasLang {
				languageMap[langDir] = term
			}
			if _, found := languageMap["@none"]; !found {
				languageMap["@none"] = term
			}
			if _, found := typeMap["@none"]; !found {
				typeMap["@none"] = term
			}
		} else {
			// 3.11.1)
			languageMap := typeLanguageMap["@language"].(map[string]interface{})
			// 3.11.2)
			if _, hasLang := languageMap[defaultLanguage]; !hasLang {
				languageMap[defaultLanguage] = term
			}
			// 3.11.3)
			if _, hasNone := languageMap["@none"]; !hasNone {
				languageMap["@none"] = term
			}
			// 3.11.4)
			typeMap := typeLanguageMap["@type"].(map[string]interface{})
			// 3.11.5)
			if _, hasNone := typeMap["@none"]; !hasNone {
				typeMap["@none"] = term
			}
		}
	}

	// 4)
	return c.inverse
}

// prefixes returns the IRIs that the terms with a true prefix flag stand for,
// in order, building them on first use. An IRI is compared as a whole string,
// so the cost of the index does not grow with the length of the IRIs.
func (c *Context) prefixes() []FastCurieEntry {
	if c.prefixIndex != nil {
		return c.prefixIndex
	}
	terms := make([]string, 0)
	for term, td := range c.TermDefinitions {
		if td != nil && td.Prefix != nil && *td.Prefix && td.ID != "" {
			terms = append(terms, term)
		}
	}
	sort.Slice(terms, func(i, j int) bool {
		if a, b := c.TermDefinitions[terms[i]].ID, c.TermDefinitions[terms[j]].ID; a != b {
			return a < b
		}
		return CompareShortestLeast(terms[i], terms[j])
	})

	index := make([]FastCurieEntry, 0, len(terms))
	for _, term := range terms {
		iri := c.TermDefinitions[term].ID
		last := len(index) - 1
		if last >= 0 && index[last].iri == iri {
			index[last].terms = append(index[last].terms, term)
			continue
		}
		parent := last
		for parent >= 0 && !strings.HasPrefix(iri, index[parent].iri) {
			parent = index[parent].parent
		}
		index = append(index, FastCurieEntry{iri: iri, terms: []string{term}, parent: parent})
	}
	c.prefixIndex = index
	return index
}

// longestPrefix returns the entry with the longest IRI that iri starts with
// and is longer than, or -1.
func longestPrefix(index []FastCurieEntry, iri string) int {
	// every IRI in the index that iri starts with is that of the entry sorted
	// just before iri or of one of its parents
	i := sort.Search(len(index), func(i int) bool { return index[i].iri >= iri }) - 1
	if i < 0 {
		return i
	}
	before := index[i].iri
	if strings.HasPrefix(iri, before) {
		return i
	}
	common := 0
	for common < min(len(before), len(iri)) && before[common] == iri[common] {
		common++
	}
	for i >= 0 && len(index[i].iri) > common {
		i = index[i].parent
	}
	return i
}

// SelectTerm picks the preferred compaction term from the inverse context entry.
// See http://www.w3.org/TR/json-ld-api/#term-selection
//
// This algorithm, invoked via the IRI Compaction algorithm, makes use of an
// active context's inverse context to find the term that is best used to
// compact an IRI. Other information about a value associated with the IRI
// is given, including which container mappings and which type mapping or
// language mapping would be best used to express the value.
func (c *Context) SelectTerm(iri string, containers []string, typeLanguage string, preferredValues []string) string {
	inv := c.GetInverse()
	// 1)
	containerMap := inv[iri].(map[string]interface{})
	// 2)
	for _, container := range containers {
		// 2.1)
		containerVal, hasContainer := containerMap[container]
		if !hasContainer {
			continue
		}
		// 2.2)
		typeLanguageMap := containerVal.(map[string]interface{})
		// 2.3)
		valueMap := typeLanguageMap[typeLanguage].(map[string]interface{})

		// 2.4 )
		for _, item := range preferredValues {
			// 2.4.1
			itemVal, containsItem := valueMap[item]
			if !containsItem {
				continue
			}
			// 2.4.2
			return itemVal.(string)
		}
	}
	// 3)
	return ""
}

// GetContainer retrieves container mapping for the given property.
func (c *Context) GetContainer(property string) []string {
	td, ok := c.termDefinition(property)
	if ok && td != nil && td.Container != nil {
		return td.Container
	}

	return []string{}
}

// GetContainer retrieves container mapping for the given property.
func (c *Context) HasContainerMapping(property string, val string) bool {
	td, ok := c.termDefinition(property)
	if ok && td != nil && td.Container != nil {
		for _, container := range td.Container {
			if container == val {
				return true
			}
		}
	}

	return false
}

// isNone reports whether a key of a map container reads as @none: the keyword
// itself or a term for it. No other form of a key can expand to a keyword.
func (c *Context) isNone(key string) bool {
	if key == "@none" {
		return true
	}
	td := c.GetTermDefinition(key)
	return td != nil && td.ID == "@none"
}

// IsReverseProperty returns true if the given property is a reverse property
func (c *Context) IsReverseProperty(property string) bool {
	td := c.GetTermDefinition(property)
	if td == nil {
		return false
	}
	return td.Reverse
}

// GetTypeMapping returns type mapping for the given property
func (c *Context) GetTypeMapping(property string) string {
	// default type
	td := c.GetTermDefinition(property)
	if td != nil && td.Type != "" {
		return td.Type
	}
	return ""
}

// GetLanguageMapping returns language mapping for the given property
func (c *Context) GetLanguageMapping(property string) string {
	td := c.GetTermDefinition(property)
	if td != nil && td.HasLanguage {
		if td.Language != nil {
			return *td.Language
		}
		return ""
	}

	if c.Values.HasLanguage {
		return c.Values.Language
	}

	return ""
}

// GetDirectionMapping returns direction mapping for the given property
func (c *Context) GetDirectionMapping(property string) string {
	td := c.GetTermDefinition(property)
	if td != nil && td.HasDirection {
		if td.Direction != nil {
			return *td.Direction
		}
		return ""
	}

	if defaultDir := c.Values.Direction; defaultDir != "" {
		return defaultDir
	}

	return ""
}

// GetTermDefinition returns a term definition for the given key
func (c *Context) GetTermDefinition(key string) *TermDefinition {
	if value, ok := c.termDefinition(key); ok {
		return value
	}
	return nil
}

// ExpandValue expands the given value by using the coercion and keyword rules in the context.
func (c *Context) ExpandValue(activeProperty string, value interface{}) (interface{}, error) {
	var rval = make(map[string]interface{})
	td := c.GetTermDefinition(activeProperty)

	// If the active property has a type mapping in active context that is @id, return a new JSON object
	// containing a single key-value pair where the key is @id and the value is the result of using
	// the IRI Expansion algorithm, passing active context, value, and true for document relative.
	if td != nil && td.Type == "@id" {
		if strVal, isString := value.(string); isString {
			var err error
			rval["@id"], err = c.ExpandIri(strVal, true, false, nil, nil)
			if err != nil {
				return nil, err
			}
			if keywordLike(strVal) { // §5.2.2 step 2: expands to null
				if err := c.rejectKeywordLike(InvalidIDValue, strVal); err != nil {
					return nil, err
				}
				rval["@id"] = nil
			}
		} else {
			rval["@value"] = value
		}
		return rval, nil
	}
	// If active property has a type mapping in active context that is @vocab, return a new JSON object
	// containing a single key-value pair where the key is @id and the value is the result of using
	// the IRI Expansion algorithm, passing active context, value, true for vocab, and true for document relative.
	if td != nil && td.Type == "@vocab" {
		if strVal, isString := value.(string); isString {
			var err error
			rval["@id"], err = c.ExpandIri(strVal, true, true, nil, nil)
			if err != nil {
				return nil, err
			}
			if keywordLike(strVal) { // §5.2.2 step 2: expands to null
				if err := c.rejectKeywordLike(InvalidIDValue, strVal); err != nil {
					return nil, err
				}
				rval["@id"] = nil
			}
		} else {
			rval["@value"] = value
		}
		return rval, nil
	}

	// 3)
	rval["@value"] = value
	// 4)
	if td != nil && td.Type != "" && td.Type != "@id" && td.Type != "@vocab" &&
		td.Type != "@none" {
		rval["@type"] = td.Type
	} else if _, isString := value.(string); isString {
		// 5.1)
		if containsLang := td != nil && td.HasLanguage; containsLang {
			langVal := td.Language
			if langVal != nil {
				rval["@language"] = *langVal
			}
		} else if defaultLangVal := c.Values.Language; c.Values.HasLanguage {
			rval["@language"] = defaultLangVal
		}

		if containsDir := td != nil && td.HasDirection; containsDir {
			dirVal := td.Direction
			if dirVal != nil {
				rval["@direction"] = *dirVal
			}
		} else if dirVal := c.Values.Direction; dirVal != "" {
			rval["@direction"] = dirVal
		}
	}
	return rval, nil
}

// Serialize transforms the context back into JSON form. It writes only
// @id, @reverse, @type, @container and @language of each term, and
// @container and @protected of @type, so the result is not a full copy of
// the context it was parsed from.
func (c *Context) Serialize() (map[string]interface{}, error) {
	if c.base != nil {
		return c.flat().Serialize()
	}
	ctx := make(map[string]interface{})

	baseVal := c.Values.Base
	hasBase := baseVal != ""
	if hasBase && baseVal != c.options.Base {
		ctx["@base"] = baseVal
	}
	if versionVal := c.Values.Version; versionVal != nil {
		ctx["@version"] = *versionVal
	}
	if langVal := c.Values.Language; c.Values.HasLanguage {
		ctx["@language"] = langVal
	}
	if dirVal := c.Values.Direction; dirVal != "" {
		ctx["@direction"] = dirVal
	}
	if vocabVal := c.Values.Vocab; vocabVal != nil {
		ctx["@vocab"] = *vocabVal
	}
	for term, definition := range c.TermDefinitions {
		// A term set to null has no definition.
		if definition == nil {
			ctx[term] = nil
			continue
		}
		// §4.2.2 step 4: @type takes only a non-empty map of @container: @set
		// and @protected; any other form is a keyword redefinition.
		if term == "@type" {
			defn := map[string]interface{}{}
			if definition.Container != nil {
				defn["@container"] = "@set"
			}
			if definition.Protected || len(defn) == 0 {
				defn["@protected"] = definition.Protected
			}
			ctx[term] = defn
			continue
		}
		langVal, hasLang := definition.Language, definition.HasLanguage
		containerVal, hasContainer := definition.Container, definition.Container != nil
		typeMapping := definition.Type
		if !hasLang && !hasContainer && typeMapping == "" && !definition.Reverse {
			var cid interface{}
			id := definition.ID
			if id == "" {
				cid = nil
				ctx[term] = cid
			} else if IsKeyword(id) {
				ctx[term] = id
			} else {
				var err error
				cid, err = c.CompactIri(id, nil, false, false)
				if err != nil {
					return nil, err
				}
				if term == cid {
					ctx[term] = id
				} else {
					ctx[term] = cid
				}
				ctx[term] = cid
			}
		} else {
			defn := make(map[string]interface{})
			id := definition.ID
			cid, err := c.CompactIri(id, nil, false, false)
			if err != nil {
				return nil, err
			}
			reverseProperty := definition.Reverse
			if !(term == cid && !reverseProperty) {
				if reverseProperty {
					defn["@reverse"] = cid
				} else {
					defn["@id"] = cid
				}
			}
			if typeMapping != "" {
				if IsKeyword(typeMapping) {
					defn["@type"] = typeMapping
				} else {
					defn["@type"], err = c.CompactIri(typeMapping, nil, true, false)
					if err != nil {
						return nil, err
					}
				}
			}
			if hasContainer {
				if len(containerVal) == 1 {
					defn["@container"] = containerVal[0]
				} else {
					defn["@container"] = containerVal
				}
			}
			if hasLang {
				if langVal == nil {
					defn["@language"] = nil
				} else {
					defn["@language"] = *langVal
				}
			}
			ctx[term] = defn
		}
	}

	rval := make(map[string]interface{})
	if len(ctx) != 0 {
		rval["@context"] = ctx
	}
	return rval, nil
}

// versionNumber reads @version as a number, whether the context was decoded
// into float64 or, with UseNumber, into json.Number.
func versionNumber(value interface{}) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// applyScoped processes td's scoped context against c, counting it toward
// JsonLdOptions.MaxScopedContexts first.
func (c *Context) applyScoped(td *TermDefinition, propagate, overrideProtected bool) (*Context, error) {
	if err := c.countContext(); err != nil {
		return nil, err
	}
	return c.parse(td.Context, td.BaseURL, nil, false, propagate, false, overrideProtected)
}

// countContext counts one application of a scoped or embedded context toward
// JsonLdOptions.MaxScopedContexts.
func (c *Context) countContext() error {
	if c.scopedApplied == nil || c.options == nil || c.options.MaxScopedContexts <= 0 {
		return nil
	}
	if *c.scopedApplied >= c.options.MaxScopedContexts {
		return NewJsonLdError(ScopedContextOverflow, c.options.MaxScopedContexts)
	}
	*c.scopedApplied++
	return nil
}
