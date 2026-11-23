package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/openrouter"
	"github.com/Kolonnade/Agora/internal/store"
)

// Models (0094): what the owner's runners can run, for agents choosing a
// model. The runners' reports (0093) say which IDs work; OpenRouter's public
// catalogue adds details and, with include_catalog, models OpenCode doesn't
// list yet (not runnable).

// ModelRunner is one runner that offers a model.
type ModelRunner struct {
	Name     string `json:"name"`
	Hostname string `json:"hostname"`
	KeyID    string `json:"key_id"`
	Online   bool   `json:"online"`
}

// ModelEntry is one model in GET /api/v1/models.
type ModelEntry struct {
	// ID is what an agent's model takes (update_agent model).
	ID      string `json:"id"`
	Runtime string `json:"runtime"`
	// Provider is who serves it to the runtime (openrouter, lmstudio,
	// opencode, anthropic, openai); Author who made it (anthropic, qwen…).
	Provider string     `json:"provider"`
	Author   string     `json:"author"`
	Name     string     `json:"name,omitempty"`
	Context  int64      `json:"context,omitempty"`
	Output   int64      `json:"output,omitempty"`
	Price    *ModelCost `json:"price,omitempty"`
	// Reasoning and Tools are null when nothing says.
	Reasoning *bool  `json:"reasoning"`
	Tools     *bool  `json:"tools"`
	Released  string `json:"released,omitempty"`
	// Runnable: one of the owner's runners reports it, so an agent can use
	// it. Catalogue-only models are not.
	Runnable bool `json:"runnable"`
	// Source is runner (a runner reported it), suggested (Agora's
	// suggestion for a runtime a runner has) or catalog (OpenRouter only).
	Source  string        `json:"source"`
	Runners []ModelRunner `json:"runners"`
	// OpenRouterID is the model's ID on OpenRouter, when it goes through it.
	OpenRouterID string `json:"openrouter_id,omitempty"`
	// Stale: a runner reported its last good list (it couldn't list now).
	Stale bool `json:"models_stale,omitempty"`
	// Image: the model's output includes images, so it can be an agent's
	// image_model (0096); ImagePrice is OpenRouter's price for images.
	Image      bool                   `json:"image,omitempty"`
	ImagePrice *openrouter.ImagePrice `json:"image_price,omitempty"`
}

// ModelDetail is GET /api/v1/models/{id}: an entry with OpenRouter's
// description, parameters and providers.
type ModelDetail struct {
	ModelEntry
	Description      string                `json:"description,omitempty"`
	Parameters       []string              `json:"supported_parameters,omitempty"`
	InputModalities  []string              `json:"input_modalities,omitempty"`
	OutputModalities []string              `json:"output_modalities,omitempty"`
	KnowledgeCutoff  string                `json:"knowledge_cutoff,omitempty"`
	Endpoints        []openrouter.Endpoint `json:"endpoints"`
}

// Sort orders of GET /api/v1/models.
var modelSorts = map[string]string{
	"default": "runnable first, then newest release first, then name",
	"newest":  "newest release first, then name",
	"price":   "cheapest first (input price, then output price; unknown prices last)",
	"context": "largest context first, then name",
	"name":    "name A–Z, then id",
}

const (
	defaultModelLimit = 50
	maxModelLimit     = 200
)

// OpenRouter returns the client model lookups use, so tests can set its
// clock and TTL.
func (a *API) OpenRouter() *openrouter.Client { return a.openRouter }

type modelQuery struct {
	runtime, runner, agent, author, q string
	tools, reasoning                  *bool
	minContext                        int64
	maxIn, maxOut                     *float64
	catalog                           bool
	output                            string
	sort                              string
	limit, offset                     int
}

func parseModelQuery(r *http.Request) (modelQuery, string) {
	v := r.URL.Query()
	mq := modelQuery{runtime: v.Get("runtime"), runner: strings.TrimSpace(v.Get("runner")), agent: strings.TrimPrefix(strings.TrimSpace(v.Get("agent")), "@"),
		author: strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmp.Or(v.Get("author"), v.Get("provider"))), "~")),
		q:      strings.ToLower(strings.TrimSpace(v.Get("q"))), sort: cmp.Or(v.Get("sort"), "default"), limit: defaultModelLimit}
	if mq.runtime != "" {
		if _, ok := runtimeByID(mq.runtime); !ok {
			return mq, "runtime must be claude, codex or opencode"
		}
	}
	switch mq.output = strings.ToLower(strings.TrimSpace(v.Get("output"))); mq.output {
	case "", "image", "text":
	default:
		return mq, "output must be image (models that make images, for an agent's image_model) or text"
	}
	if _, ok := modelSorts[mq.sort]; !ok {
		return mq, "sort must be default, newest, price, context or name"
	}
	boolean := func(name string) (*bool, bool) {
		switch strings.ToLower(v.Get(name)) {
		case "":
			return nil, true
		case "true", "1", "yes":
			t := true
			return &t, true
		case "false", "0", "no":
			f := false
			return &f, true
		}
		return nil, false
	}
	var ok bool
	if mq.tools, ok = boolean("tools"); !ok {
		return mq, "tools must be true or false"
	}
	if mq.reasoning, ok = boolean("reasoning"); !ok {
		return mq, "reasoning must be true or false"
	}
	if c, ok := boolean("include_catalog"); !ok {
		return mq, "include_catalog must be true or false"
	} else if c != nil {
		mq.catalog = *c
	}
	if s := v.Get("min_context"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return mq, "min_context must be a whole number of tokens"
		}
		mq.minContext = n
	}
	price := func(name string) (*float64, bool) {
		s := v.Get(name)
		if s == "" {
			return nil, true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 || f != f {
			return nil, false
		}
		return &f, true
	}
	if mq.maxIn, ok = price("max_input_price"); !ok {
		return mq, "max_input_price must be dollars per million tokens, 0 or more"
	}
	if mq.maxOut, ok = price("max_output_price"); !ok {
		return mq, "max_output_price must be dollars per million tokens, 0 or more"
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return mq, "limit must be 1 to 200"
		}
		mq.limit = min(n, maxModelLimit)
	}
	if s := v.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return mq, "offset must be 0 or more"
		}
		mq.offset = n
	}
	return mq, ""
}

// modelRunners picks the owner's runners to look at: one named by runner,
// the one an agent is pinned to, or all of them.
func modelRunners(all []store.Runner, mq modelQuery) ([]store.Runner, string) {
	if mq.runner != "" {
		for _, u := range all {
			if u.KeyID == mq.runner || strings.EqualFold(u.Name, mq.runner) || strings.EqualFold(u.Hostname, mq.runner) {
				return []store.Runner{u}, ""
			}
		}
		return nil, "no runner of yours is named " + strconv.Quote(mq.runner) + " (a runner's name, hostname or key id, as list_agent_runtimes shows them)"
	}
	if mq.agent != "" {
		for _, u := range all {
			if slices.Contains(u.Agents, mq.agent) {
				return []store.Runner{u}, ""
			}
		}
	}
	return all, ""
}

// providerAuthor splits a runtime's model ID into who serves it and who
// made it.
func providerAuthor(runtime, id string) (provider, author, orID string) {
	switch runtime {
	case "claude":
		return "anthropic", "anthropic", ""
	case "codex":
		return "openai", "openai", ""
	}
	parts := strings.Split(id, "/")
	provider = parts[0]
	author = provider
	if len(parts) >= 3 {
		author = strings.TrimPrefix(parts[1], "~")
	}
	if provider == "openrouter" && len(parts) >= 3 {
		orID = strings.Join(parts[1:], "/")
	}
	return provider, author, orID
}

func boolPtr(b bool) *bool { return &b }

// modelEntries lists the models runners report (and the suggestions for
// runtimes they have), detailed from the catalogue, plus with catalog the
// catalogue's other models. Only runtime and catalog of mq apply here.
func (a *API) modelEntries(ctx context.Context, runners []store.Runner, mq modelQuery) ([]ModelEntry, map[string]openrouter.Model, string) {
	var out []ModelEntry
	byID := map[string]int{} // runtime + " " + id → index in out
	for _, rt := range Runtimes {
		if mq.runtime != "" && rt.ID != mq.runtime {
			continue
		}
		var having []ModelRunner
		for _, u := range runners {
			var rep map[string]reportedRuntime
			if json.Unmarshal(u.Runtimes, &rep) != nil {
				continue
			}
			rr, ok := rep[rt.ID]
			if !ok {
				continue
			}
			mr := ModelRunner{Name: u.Name, Hostname: u.Hostname, KeyID: u.KeyID, Online: u.Online}
			having = append(having, mr)
			ids, info := rr.modelsOf()
			for _, id := range ids {
				k := rt.ID + " " + id
				i, seen := byID[k]
				if !seen {
					if len(out) >= 4*maxRuntimeModels {
						break
					}
					p, au, or := providerAuthor(rt.ID, id)
					out = append(out, ModelEntry{ID: id, Runtime: rt.ID, Provider: p, Author: au, OpenRouterID: or, Runnable: true, Source: "runner"})
					i = len(out) - 1
					byID[k] = i
				}
				e := &out[i]
				e.Runners = append(e.Runners, mr)
				e.Stale = e.Stale || rr.ModelsStale
				// Runners come most recently seen first: the first details win.
				if d, ok := info[id]; ok && e.Name == "" && e.Context == 0 && e.Price == nil {
					e.Name, e.Context, e.Output, e.Released = d.Name, d.Context, d.Output, d.Released
					if d.Cost != nil {
						c := *d.Cost
						e.Price = &c
					}
					e.Reasoning = boolPtr(d.Reasoning)
					if e.OpenRouterID != "" {
						// kolo (0093) reports only OpenRouter models that call tools.
						e.Tools = boolPtr(true)
					}
				}
			}
		}
		if len(having) == 0 {
			continue
		}
		for _, id := range rt.Models { // Agora's suggestions for the runtime
			if _, seen := byID[rt.ID+" "+id]; seen {
				continue
			}
			p, au, _ := providerAuthor(rt.ID, id)
			out = append(out, ModelEntry{ID: id, Runtime: rt.ID, Provider: p, Author: au, Runnable: true, Source: "suggested", Runners: slices.Clone(having)})
			byID[rt.ID+" "+id] = len(out) - 1
		}
	}

	needCatalog := mq.catalog && (mq.runtime == "" || mq.runtime == "opencode")
	for _, e := range out {
		needCatalog = needCatalog || e.OpenRouterID != ""
	}
	if !needCatalog {
		return out, nil, ""
	}
	cat, st, err := a.openRouter.Models(ctx)
	warning := st.Warning
	if err != nil {
		warning = err.Error() + ": details from OpenRouter (and include_catalog models) are missing; the runners' own details are shown"
	}
	catalog := make(map[string]openrouter.Model, len(cat))
	for _, m := range cat {
		catalog[m.ID] = m
	}
	listed := map[string]bool{}
	for i := range out {
		e := &out[i]
		if e.OpenRouterID == "" {
			continue
		}
		listed[e.OpenRouterID] = true
		if m, ok := catalog[e.OpenRouterID]; ok {
			fillFromCatalog(e, m)
		}
	}
	if mq.catalog && (mq.runtime == "" || mq.runtime == "opencode") {
		for _, m := range cat {
			if listed[m.ID] {
				continue
			}
			e := ModelEntry{ID: "openrouter/" + m.ID, Runtime: "opencode", Provider: "openrouter", Author: strings.TrimPrefix(strings.SplitN(m.ID, "/", 2)[0], "~"),
				OpenRouterID: m.ID, Source: "catalog", Runners: []ModelRunner{}}
			fillFromCatalog(&e, m)
			out = append(out, e)
		}
	}
	return out, catalog, warning
}

// imageModelEntries lists OpenRouter's catalogue models whose output
// includes images (0096): the choices for an agent's image_model. No runner
// needs to report them, since kolo calls OpenRouter for them itself; they
// are not runnable as an agent's model.
func (a *API) imageModelEntries(ctx context.Context) ([]ModelEntry, string) {
	cat, st, err := a.openRouter.Models(ctx)
	if err != nil {
		return nil, err.Error() + ": the image models can't be listed now; image_model still takes an openrouter/<author>/<slug> ID"
	}
	var out []ModelEntry
	for _, m := range cat {
		if !m.Images() {
			continue
		}
		e := ModelEntry{ID: imageModelPrefix + m.ID, Provider: "openrouter", Author: strings.TrimPrefix(strings.SplitN(m.ID, "/", 2)[0], "~"),
			OpenRouterID: m.ID, Source: "catalog", Runners: []ModelRunner{}}
		fillFromCatalog(&e, m)
		out = append(out, e)
	}
	return out, st.Warning
}

// fillFromCatalog adds what a runner didn't say. The runner's details win:
// they are what its OpenCode uses.
func fillFromCatalog(e *ModelEntry, m openrouter.Model) {
	if e.Name == "" {
		e.Name = m.Name
	}
	if e.Context == 0 {
		e.Context = m.Context
	}
	if e.Output == 0 {
		e.Output = m.Output
	}
	if e.Price == nil && m.Price != nil {
		e.Price = &ModelCost{Input: m.Price.Input, Output: m.Price.Output}
	}
	if e.Reasoning == nil || !*e.Reasoning {
		e.Reasoning = boolPtr(m.Reasoning())
	}
	e.Tools = boolPtr(m.Tools())
	e.Image, e.ImagePrice = m.Images(), m.ImagePrice
	if e.Released == "" && m.Created > 0 {
		e.Released = time.Unix(m.Created, 0).UTC().Format(time.DateOnly)
	}
}

func (mq modelQuery) match(e ModelEntry) bool {
	if (mq.output == "image" && !e.Image) || (mq.output == "text" && e.Image) {
		return false
	}
	if mq.author != "" && !strings.EqualFold(e.Author, mq.author) && !strings.EqualFold(e.Provider, mq.author) {
		return false
	}
	if mq.tools != nil && (e.Tools != nil && *e.Tools) != *mq.tools {
		return false
	}
	if mq.reasoning != nil && (e.Reasoning != nil && *e.Reasoning) != *mq.reasoning {
		return false
	}
	if mq.minContext > 0 && e.Context < mq.minContext {
		return false
	}
	if mq.maxIn != nil && (e.Price == nil || e.Price.Input > *mq.maxIn) {
		return false
	}
	if mq.maxOut != nil && (e.Price == nil || e.Price.Output > *mq.maxOut) {
		return false
	}
	if mq.q != "" {
		hay := strings.ToLower(e.ID + " " + e.Name + " " + e.Author + " " + e.Provider)
		for _, w := range strings.Fields(mq.q) {
			if !strings.Contains(hay, w) {
				return false
			}
		}
	}
	return true
}

func sortModels(ms []ModelEntry, order string) {
	byName := func(a, b ModelEntry) int {
		return cmp.Or(cmp.Compare(strings.ToLower(cmp.Or(a.Name, a.ID)), strings.ToLower(cmp.Or(b.Name, b.ID))), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Runtime, b.Runtime))
	}
	newest := func(a, b ModelEntry) int { return cmp.Compare(b.Released, a.Released) } // "" sorts last
	slices.SortStableFunc(ms, func(a, b ModelEntry) int {
		switch order {
		case "newest":
			return cmp.Or(newest(a, b), byName(a, b))
		case "price":
			if (a.Price == nil) != (b.Price == nil) {
				if a.Price == nil {
					return 1
				}
				return -1
			}
			if a.Price != nil {
				if c := cmp.Or(cmp.Compare(a.Price.Input, b.Price.Input), cmp.Compare(a.Price.Output, b.Price.Output)); c != 0 {
					return c
				}
			}
			return byName(a, b)
		case "context":
			return cmp.Or(cmp.Compare(b.Context, a.Context), byName(a, b))
		case "name":
			return byName(a, b)
		}
		if a.Runnable != b.Runnable {
			if a.Runnable {
				return -1
			}
			return 1
		}
		return cmp.Or(newest(a, b), byName(a, b))
	})
}

func (a *API) listModels(w http.ResponseWriter, r *http.Request) {
	mq, msg := parseModelQuery(r)
	if msg != "" {
		bad(w, msg)
		return
	}
	all, err := a.st.Runners(r.Context(), principal(r).Person())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	runners, msg := modelRunners(all, mq)
	if msg != "" {
		writeErr(w, http.StatusNotFound, "not_found", msg)
		return
	}
	var entries []ModelEntry
	var warning string
	if mq.output == "image" {
		entries, warning = a.imageModelEntries(r.Context())
	} else {
		entries, _, warning = a.modelEntries(r.Context(), runners, mq)
	}
	matched := []ModelEntry{}
	for _, e := range entries {
		if mq.match(e) {
			matched = append(matched, e)
		}
	}
	sortModels(matched, mq.sort)
	page := []ModelEntry{}
	if mq.offset < len(matched) {
		page = matched[mq.offset:min(len(matched), mq.offset+mq.limit)]
	}
	out := map[string]any{"models": page, "total": len(matched), "offset": mq.offset, "limit": mq.limit,
		"sort": mq.sort, "order": modelSorts[mq.sort], "runners": modelRunnerList(runners)}
	if next := mq.offset + len(page); next < len(matched) {
		out["next_offset"] = next
	}
	if warning != "" {
		out["warning"] = warning
	}
	writeJSON(w, http.StatusOK, out)
}

func modelRunnerList(rs []store.Runner) []ModelRunner {
	out := []ModelRunner{}
	for _, u := range rs {
		out = append(out, ModelRunner{Name: u.Name, Hostname: u.Hostname, KeyID: u.KeyID, Online: u.Online})
	}
	return out
}

func (a *API) getModel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	mq, msg := parseModelQuery(r)
	if msg != "" {
		bad(w, msg)
		return
	}
	if id == "" || len(id) > 200 {
		notFound(w)
		return
	}
	all, err := a.st.Runners(r.Context(), principal(r).Person())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	runners, msg := modelRunners(all, mq)
	if msg != "" {
		writeErr(w, http.StatusNotFound, "not_found", msg)
		return
	}
	mq.catalog = true
	entries, catalog, warning := a.modelEntries(r.Context(), runners, mq)
	// The exact ID first (runnable before catalogue), then an OpenRouter ID
	// given without openrouter/.
	var found *ModelEntry
	for _, pass := range []func(ModelEntry) bool{
		func(e ModelEntry) bool { return e.ID == id },
		func(e ModelEntry) bool { return e.OpenRouterID != "" && e.OpenRouterID == id },
	} {
		for i := range entries {
			if pass(entries[i]) && (found == nil || (!found.Runnable && entries[i].Runnable)) {
				found = &entries[i]
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		writeErr(w, http.StatusNotFound, "not_found", "no such model on your runners or in OpenRouter's catalogue; list_models shows the IDs")
		return
	}
	d := ModelDetail{ModelEntry: *found, Endpoints: []openrouter.Endpoint{}}
	if m, ok := catalog[d.OpenRouterID]; ok {
		d.Description, d.Parameters, d.InputModalities, d.OutputModalities, d.KnowledgeCutoff = m.Description, m.Parameters, m.InputModes, m.OutputModes, m.KnowledgeDate
	}
	if d.OpenRouterID != "" {
		eps, st, err := a.openRouter.Endpoints(r.Context(), d.OpenRouterID)
		switch {
		case err != nil:
			warning = strings.TrimPrefix(warning+"; ", "; ") + "OpenRouter's providers for this model are unavailable: " + err.Error()
		case !eps.Missing:
			d.Endpoints = eps.Endpoints
			if d.Description == "" {
				d.Description = eps.Description
			}
			if st.Warning != "" {
				warning = strings.TrimPrefix(warning+"; ", "; ") + st.Warning
			}
		}
	}
	out := map[string]any{"model": d}
	if warning != "" {
		out["warning"] = warning
	}
	writeJSON(w, http.StatusOK, out)
}
