package runner

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/redact"
	"github.com/Kolonnade/Karyatid/runtime"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// generate_image (0096): an agent with an image model (an OpenRouter model
// whose output includes images; those models can't call tools, so they can't
// drive an agent) makes images through this tool on the run's local MCP
// server. kolo itself calls OpenRouter's chat completions with the runner's
// own OpenRouter key; the key never reaches the CLI, Agora, the log, the
// tool's answer or any file the agent can read.

// Defaults for generate_image.
const (
	DefaultOpenRouterURL = "https://openrouter.ai/api/v1"
	DefaultImageTimeout  = 3 * time.Minute
	DefaultImageMaxBytes = 32 << 20
	// DefaultImagesPerRun is how many images one run may ask OpenRouter for
	// (0260).
	DefaultImagesPerRun = 20
	// MaxImages is the most images one call makes.
	MaxImages = 4
	// maxAuthFile bounds OpenCode's credentials file.
	maxAuthFile = 1 << 20
)

// GenerateImageDescription is the generate_image tool's description.
const GenerateImageDescription = "Make an image with your image model (an OpenRouter model chosen by your owner) from a text prompt, and get its local file path, type, size and cost. " +
	"Describe the picture fully: subject, style, colours, any text to show on it (spelled exactly) and the layout. " +
	"Without room, the images are saved in your outbox and attached to your reply when the run ends. " +
	"With room (a room you are in), each is also uploaded there and you get its asset_id: attach it to a message (post_message attachments), " +
	"or put it in an artifact with a file entry {\"path\": \"img/flyer.png\", \"asset\": \"<asset_id>\"} in create_artifact or update_artifact (a flyer is an artifact page with its image). " +
	"Images are PNG (or WebP or JPEG, as the model gives them). The runner pays with its own OpenRouter key, which you never see: never write a script or call OpenRouter with a key yourself. " +
	"If it says there is no key or no image model, or OpenRouter refuses, tell your owner what it says and ask them to fix it."

type generateImageIn struct {
	Prompt string `json:"prompt" jsonschema:"what to draw, in full: subject, style, colours, exact text to show, layout"`
	Size   string `json:"size,omitempty" jsonschema:"an aspect ratio (1:1, 2:3, 3:2, 3:4, 4:3, 4:5, 5:4, 9:16, 16:9, 21:9), a size such as 1024x1536 (its nearest ratio), or a resolution 1K, 2K or 4K; default the model's (usually square)"`
	Count  int    `json:"count,omitempty" jsonschema:"how many images, 1 to 4 (default 1)"`
	Name   string `json:"name,omitempty" jsonschema:"the file name, without extension (e.g. flyer); default image"`
	Room   string `json:"room,omitempty" jsonschema:"a room you are in (its slug): also upload each image there and return its asset_id, for a message attachment or an artifact's asset entry. Then the images are not attached to your reply by themselves"`
}

// GeneratedImage is one image generate_image saved.
type GeneratedImage struct {
	Path        string `json:"path"`
	File        string `json:"file"`
	ContentType string `json:"content_type"`
	Bytes       int64  `json:"bytes"`
	AssetID     string `json:"asset_id,omitempty"`
	// UploadError says why the upload to the room failed; the image is
	// then in the outbox instead.
	UploadError string `json:"upload_error,omitempty"`
}

// imageError is a failure generate_image explains to the agent.
type imageError struct{ msg string }

func (e *imageError) Error() string { return e.msg }

func imageErr(format string, a ...any) error { return &imageError{fmt.Sprintf(format, a...)} }

// errNoOpenRouterKey: neither OPENROUTER_API_KEY nor OpenCode's login.
var errNoOpenRouterKey = errors.New("no OpenRouter key")

// openRouterKey finds the runner's OpenRouter key. Precedence:
//  1. OPENROUTER_API_KEY in the runner's own environment (Environ);
//  2. OpenCode's stored OpenRouter credential: the "openrouter" entry of
//     its auth.json (OpenCodeAuth, else $XDG_DATA_HOME/opencode/auth.json,
//     else ~/.local/share/opencode/auth.json), {"type": "api", "key": ...},
//     as `opencode auth login` writes it. OpenCode 2's database comes
//     first (openCodeStoredKey).
//
// source names where it came from (never the key). The file is read each
// call, so a new login works without a restart.
func (r *Runner) openRouterKey() (key, source string, err error) {
	env := r.Environ
	if env == nil {
		env = os.Environ()
	}
	if v := strings.TrimSpace(envValue(env, "OPENROUTER_API_KEY")); v != "" {
		return v, "OPENROUTER_API_KEY", nil
	}
	if key, path := r.openCodeStoredKey(env); key != "" {
		return key, "OpenCode's OpenRouter login (" + path + ")", nil
	}
	path := r.openCodeAuthPath(env)
	if path == "" {
		return "", "", errNoOpenRouterKey
	}
	// An agent on OpenCode 1 can change it: don't wait for a pipe.
	h, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", "", errNoOpenRouterKey
	}
	defer h.Close()
	st, err := h.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxAuthFile {
		return "", "", errNoOpenRouterKey
	}
	b, err := io.ReadAll(io.LimitReader(h, maxAuthFile))
	if err != nil {
		return "", "", errNoOpenRouterKey
	}
	var auth map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	if json.Unmarshal(b, &auth) != nil {
		return "", "", errNoOpenRouterKey
	}
	if e, ok := auth["openrouter"]; ok && (e.Type == "" || e.Type == "api") && strings.TrimSpace(e.Key) != "" {
		return strings.TrimSpace(e.Key), "OpenCode's OpenRouter login (" + path + ")", nil
	}
	return "", "", errNoOpenRouterKey
}

// openCodeStoredKey is the OpenRouter key OpenCode 2 has saved, and where: it
// keeps sign-ins in its database, and leaves an auth.json from 1.x as it was.
func (r *Runner) openCodeStoredKey(env []string) (key, from string) {
	if r.OpenCodeAuth != "" || r.Detector == nil {
		return "", ""
	}
	oc, ok := r.Detector.Get(context.Background())[cli.OpenCode]
	if !ok || strings.HasPrefix(oc.Version, "1.") {
		return "", ""
	}
	home := r.Home
	if home == "" {
		home = r.homeDir()
	}
	key, err := runtime.OpenCodeAPIKey(r.Detector.Bin(cli.OpenCode), home, env, "openrouter")
	if err != nil {
		r.logf("%v", err)
	}
	return strings.TrimSpace(key), "its database"
}

// openCodeAuthPath is where OpenCode keeps its credentials.
func (r *Runner) openCodeAuthPath(env []string) string {
	if r.OpenCodeAuth != "" {
		return r.OpenCodeAuth
	}
	if x := envValue(env, "XDG_DATA_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "opencode", "auth.json")
	}
	home := r.Home
	if home == "" {
		home = envValue(env, "HOME")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "share", "opencode", "auth.json")
}

// addGenerateImage registers generate_image for a run whose agent has an
// image model.
func (r *Runner) addGenerateImage(srv *sdk.Server, run *Run) {
	sdk.AddTool(srv, &sdk.Tool{Name: "generate_image", Description: GenerateImageDescription},
		func(ctx context.Context, _ *sdk.CallToolRequest, in generateImageIn) (*sdk.CallToolResult, any, error) {
			out, err := r.generateImage(ctx, run, in)
			if err != nil {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, nil, nil
			}
			b, _ := json.MarshalIndent(out, "", "  ")
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(b)}}}, nil, nil
		})
}

// imageResult is generate_image's answer.
type imageResult struct {
	Images []GeneratedImage `json:"images"`
	Model  string           `json:"model"`
	// CostUSD is what OpenRouter reports the calls cost, when it does.
	CostUSD *float64    `json:"cost_usd,omitempty"`
	Usage   *imageUsage `json:"usage,omitempty"`
	// Text is what the model said with the images, if anything.
	Text string `json:"text,omitempty"`
	Note string `json:"note"`
}

type imageUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// takeImage counts one request to OpenRouter against the run's limit, and
// reports the limit and whether there was one left. Requests that fail count
// too: they can cost as well.
func (r *Runner) takeImage(run *Run) (limit int, ok bool) {
	limit = r.ImagesPerRun
	if limit == 0 {
		limit = DefaultImagesPerRun
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit > 0 && run.imageCalls >= limit {
		return limit, false
	}
	run.imageCalls++
	return limit, true
}

// generateImage makes the images and saves them. Every error it returns
// is safe to show: the key is redacted from it.
func (r *Runner) generateImage(ctx context.Context, run *Run, in generateImageIn) (res *imageResult, err error) {
	tag := "run " + short(run.ID)
	key := ""
	defer func() {
		if err != nil {
			err = &imageError{redactKey(err.Error(), key)}
			r.logf("%s: generate_image: %s", tag, truncate(oneLine(err.Error()), 300))
		}
	}()
	model := strings.TrimSpace(run.Agent.ImageModel)
	if model == "" {
		return nil, imageErr("You have no image model, so you can't make images. Ask your owner to choose one: Image model on your agent page in Agora (or update_agent image_model, with an ID from list_models output image).")
	}
	orModel := strings.TrimPrefix(model, "openrouter/")
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, imageErr("prompt is required: describe the image to make")
	}
	if len(prompt) > 32000 {
		return nil, imageErr("prompt is limited to 32000 bytes")
	}
	count := in.Count
	if count == 0 {
		count = 1
	}
	if count < 1 || count > MaxImages {
		return nil, imageErr("count must be 1 to %d", MaxImages)
	}
	imgCfg, err := imageConfig(in.Size)
	if err != nil {
		return nil, err
	}
	room := strings.TrimPrefix(strings.TrimSpace(in.Room), "#")
	outbox := ""
	if run.ws != nil {
		outbox = run.ws.Outbox
	}
	inFiles := room != "" && run.filesDir != "" && run.filesRoot != nil
	if outbox == "" && !inFiles {
		return nil, imageErr("this run has no outbox to save images in")
	}
	key, source, kerr := r.openRouterKey()
	if kerr != nil {
		return nil, imageErr("The runner %s has no OpenRouter key, so it can't make images. Ask your owner to set OPENROUTER_API_KEY in the runner's environment, "+
			"or sign OpenCode in to OpenRouter on that computer (opencode auth login), then reload the runner (kolo runner reload). Don't write a script or use a key yourself.", orStr(r.Name, "here"))
	}

	timeout := r.ImageTimeout
	if timeout <= 0 {
		timeout = DefaultImageTimeout
	}
	limit := r.ImageMaxBytes
	if limit <= 0 {
		limit = DefaultImageMaxBytes
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type img struct {
		data []byte
		ct   string
	}
	var imgs []img
	var total int64
	var cost *float64
	var usage *imageUsage
	var texts []string
	oversized := false
	// One request usually gives one image: ask again for more, at most
	// count times.
	for call := 0; call < count && len(imgs) < count; call++ {
		if n, ok := r.takeImage(run); !ok {
			msg := fmt.Sprintf("This run has asked for %d images, the most this runner allows in one run. Use the ones you have, or tell your owner: they can raise it with kolo runner --images-per-run.", n)
			if len(imgs) == 0 {
				return nil, imageErr("%s", msg)
			}
			texts = append(texts, "("+msg+")")
			break
		}
		resp, err := r.openRouterImages(cctx, key, orModel, prompt, imgCfg, limit)
		if err != nil {
			if len(imgs) > 0 {
				texts = append(texts, "(stopped after "+strconv.Itoa(len(imgs))+": "+err.Error()+")")
				break
			}
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				return nil, imageErr("OpenRouter did not answer within %s. Try again, perhaps with a simpler prompt; if it keeps failing, tell your owner.", timeout)
			}
			return nil, err
		}
		if resp.cost != nil {
			c := *resp.cost
			if cost != nil {
				c += *cost
			}
			cost = &c
		}
		if resp.usage != nil {
			if usage == nil {
				usage = &imageUsage{}
			}
			usage.PromptTokens += resp.usage.PromptTokens
			usage.CompletionTokens += resp.usage.CompletionTokens
			usage.TotalTokens += resp.usage.TotalTokens
		}
		if resp.text != "" {
			texts = append(texts, resp.text)
		}
		if len(resp.urls) == 0 {
			break
		}
		for _, u := range resp.urls {
			if len(imgs) >= count {
				break
			}
			data, ct, err := decodeImageURL(u)
			if err != nil {
				return nil, err
			}
			if total+int64(len(data)) > limit {
				oversized = true
				continue
			}
			total += int64(len(data))
			imgs = append(imgs, img{data, ct})
		}
	}
	text := truncate(strings.TrimSpace(strings.Join(texts, "\n")), 1000)
	if len(imgs) == 0 {
		if oversized {
			return nil, imageErr("The image is over this runner's limit of %s, so it was not saved. Ask for a smaller size (for example 1K), or ask your owner.", mb(limit))
		}
		msg := "The model made no image"
		if text != "" {
			msg += "; it said: " + strings.TrimRight(text, ". ")
		}
		return nil, imageErr("%s. Rephrase the prompt (the model may refuse some subjects); if it keeps refusing, tell your owner.", msg)
	}

	res = &imageResult{Model: model, CostUSD: cost, Usage: usage, Text: text, Images: []GeneratedImage{}}
	rc := r.runClient(run)
	base := imageName(in.Name)
	var ob *os.Root
	if outbox != "" {
		if ob, err = openOutbox(outbox); err != nil {
			return nil, imageErr("opening your outbox: %v", err)
		}
		defer ob.Close()
	}
	for i, im := range imgs {
		name := base
		if len(imgs) > 1 {
			name += "-" + strconv.Itoa(i+1)
		}
		root, dir := run.filesRoot, run.filesDir
		if !inFiles {
			root, dir = ob, outbox
		}
		file, err := saveNew(root, name, imageExt(im.ct), im.data)
		if err != nil {
			return nil, imageErr("saving the image: %v", err)
		}
		g := GeneratedImage{Path: filepath.Join(dir, file), File: file, ContentType: im.ct, Bytes: int64(len(im.data))}
		if room != "" {
			as, _, uerr := rc.UploadFrom(ctx, room, bytes.NewReader(im.data), g.Bytes, g.File, im.ct)
			if uerr != nil || as == nil {
				if uerr == nil {
					uerr = errors.New("no asset returned")
				}
				g.UploadError = truncate(redactKey(uerr.Error(), key), 300)
				// Attach it to the reply instead.
				if inFiles && ob != nil {
					if n, err := saveNew(ob, name, imageExt(im.ct), im.data); err == nil {
						_ = root.Remove(file)
						g.Path, g.File = filepath.Join(outbox, n), n
					}
				}
			} else {
				g.AssetID = as.ID
				if !inFiles {
					// No files folder in this run: move the uploaded copy
					// aside (as the runner does after attaching), so it
					// isn't attached to the reply as well.
					if sent, err := realDir(ob, "sent"); err == nil {
						if n, err := saveNew(sent, name, imageExt(im.ct), im.data); err == nil {
							_ = root.Remove(file)
							g.Path, g.File = filepath.Join(outbox, "sent", n), n
						}
						sent.Close()
					}
				}
			}
		}
		res.Images = append(res.Images, g)
	}
	switch {
	case room == "":
		res.Note = "Saved in your outbox: attached to your reply when the run ends (move a file out of the outbox to leave it off). " +
			"For an artifact or a message now, call generate_image with room to get an asset_id."
	default:
		res.Note = "Uploaded to #" + room + ": attach an asset_id to a message (post_message attachments), or use it in an artifact as {\"path\": \"img/<file>\", \"asset\": \"<asset_id>\"}. " +
			"The local copies are deleted when the run ends. An image whose upload failed is in your outbox instead, attached to your reply."
	}
	if oversized {
		res.Note += fmt.Sprintf(" Some images were over this runner's limit of %s and were not saved.", mb(limit))
	}
	costText := "unknown cost"
	if cost != nil {
		costText = "$" + strconv.FormatFloat(*cost, 'f', -1, 64)
	}
	r.logf("%s: generate_image with %s: %d image(s), %s, %s (key from %s)", tag, model, len(res.Images), mb(total), costText, source)
	return res, nil
}

// orImages is one OpenRouter answer, cut down.
type orImages struct {
	urls  []string
	text  string
	cost  *float64
	usage *imageUsage
}

// openRouterImages makes one chat completions request for images.
func (r *Runner) openRouterImages(ctx context.Context, key, model, prompt string, imgCfg map[string]string, limit int64) (*orImages, error) {
	body := map[string]any{
		"model":      model,
		"messages":   []map[string]any{{"role": "user", "content": prompt}},
		"modalities": []string{"image", "text"},
		"usage":      map[string]any{"include": true},
	}
	if len(imgCfg) > 0 {
		body["image_config"] = imgCfg
	}
	b, _ := json.Marshal(body)
	base := strings.TrimSuffix(orStr(r.OpenRouterURL, DefaultOpenRouterURL), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, imageErr("OpenRouter's URL is not valid: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kolo")
	req.Header.Set("X-Title", "kolo")
	hc := r.ImageHTTP
	if hc == nil {
		hc = &http.Client{}
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, imageErr("Couldn't reach OpenRouter (%v). Try again in a while; if it keeps failing, tell your owner.", err)
	}
	defer resp.Body.Close()
	// Base64 makes images a third bigger; allow for the JSON around them.
	max := limit/3*4 + 4<<20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, imageErr("Reading OpenRouter's answer failed (%v). Try again; if it keeps failing, tell your owner.", err)
	}
	if int64(len(raw)) > max {
		return nil, imageErr("OpenRouter's answer is over this runner's limit (%s of images). Ask for fewer or smaller images (for example size 1K), or ask your owner.", mb(limit))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
				Refusal string          `json:"refusal"`
				Images  []struct {
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			Cost             *float64 `json:"cost"`
			PromptTokens     int64    `json:"prompt_tokens"`
			CompletionTokens int64    `json:"completion_tokens"`
			TotalTokens      int64    `json:"total_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	jerr := json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || (jerr == nil && out.Error != nil && len(out.Choices) == 0) {
		msg := ""
		if jerr == nil && out.Error != nil {
			msg = out.Error.Message
		}
		return nil, openRouterStatusError(resp.StatusCode, truncate(oneLine(msg), 300))
	}
	if jerr != nil {
		return nil, imageErr("OpenRouter's answer is not the JSON expected. Try again; if it keeps failing, tell your owner.")
	}
	res := &orImages{}
	var texts []string
	for _, c := range out.Choices {
		for _, im := range c.Message.Images {
			if im.ImageURL.URL != "" {
				res.urls = append(res.urls, im.ImageURL.URL)
			}
		}
		if t := contentText(c.Message.Content); t != "" {
			texts = append(texts, t)
		}
		if c.Message.Refusal != "" {
			texts = append(texts, c.Message.Refusal)
		}
		if c.FinishReason == "content_filter" {
			texts = append(texts, "(stopped by the provider's content filter)")
		}
	}
	res.text = strings.Join(texts, "\n")
	if u := out.Usage; u != nil {
		if u.Cost != nil && *u.Cost >= 0 && !math.IsInf(*u.Cost, 0) && !math.IsNaN(*u.Cost) {
			c := *u.Cost
			res.cost = &c
		}
		res.usage = &imageUsage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens}
	}
	return res, nil
}

// openRouterStatusError explains a refused request.
func openRouterStatusError(status int, msg string) error {
	said := strconv.Itoa(status)
	if msg != "" {
		said += ": " + msg
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return imageErr("OpenRouter refused the runner's key (%s). Ask your owner to check the runner's OpenRouter key (OPENROUTER_API_KEY, or OpenCode's OpenRouter login).", said)
	case status == http.StatusPaymentRequired:
		return imageErr("OpenRouter says the runner's account is out of credits (%s). Ask your owner to add credits.", said)
	case status == http.StatusNotFound:
		return imageErr("OpenRouter doesn't know your image model (%s). Ask your owner to choose another Image model.", said)
	case status == http.StatusTooManyRequests:
		return imageErr("OpenRouter is rate-limiting the runner (%s). Wait a minute and try again.", said)
	case status >= 400 && status < 500:
		return imageErr("OpenRouter refused the request (%s). Rephrase the prompt or change the size; if it keeps refusing, tell your owner.", said)
	}
	return imageErr("OpenRouter failed (%s). Try again in a while; if it keeps failing, tell your owner.", said)
}

// contentText reads a message's content: a string, or text parts.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return strings.TrimSpace(strings.Join(out, "\n"))
	}
	return ""
}

// imageTypes are the image types saved, by what the bytes are.
var imageTypes = map[string]string{"image/png": ".png", "image/webp": ".webp", "image/jpeg": ".jpg"}

func imageExt(ct string) string { return imageTypes[ct] }

// decodeImageURL decodes a data: URL of an image. Other URLs are not
// fetched.
func decodeImageURL(u string) ([]byte, string, error) {
	rest, ok := strings.CutPrefix(u, "data:")
	if !ok {
		return nil, "", imageErr("OpenRouter gave the image as a link, not its bytes; kolo saves only images given inline. Tell your owner, or ask for another image model.")
	}
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok || !strings.HasSuffix(meta, ";base64") {
		return nil, "", imageErr("OpenRouter's image is not base64 data")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(payload), "=")); err != nil {
			return nil, "", imageErr("OpenRouter's image is not valid base64")
		}
	}
	ct := http.DetectContentType(data)
	if _, ok := imageTypes[ct]; !ok {
		return nil, "", imageErr("OpenRouter's image is not a PNG, WebP or JPEG (it is %s)", ct)
	}
	return data, ct, nil
}

var imageNameRE = regexp.MustCompile(`[^a-z0-9_-]+`)

// imageName makes a safe file name (without extension) from the agent's.
func imageName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, filepath.Ext(s))
	s = strings.Trim(imageNameRE.ReplaceAllString(s, "-"), "-_")
	if len(s) > 60 {
		s = strings.Trim(s[:60], "-_")
	}
	if s == "" {
		return "image"
	}
	return s
}

// saveNew writes data to a new file name+ext in dir, or name-v2+ext and so
// on, and returns its name: it never replaces a file.
func saveNew(dir *os.Root, name, ext string, data []byte) (string, error) {
	for i := 1; i < 1000; i++ {
		n := name + ext
		if i > 1 {
			n = name + "-v" + strconv.Itoa(i) + ext
		}
		f, err := dir.OpenFile(n, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			_ = dir.Remove(n)
			return "", err
		}
		return n, f.Close()
	}
	return "", errors.New("too many files with that name")
}

// aspectRatios are the ratios OpenRouter's image_config takes.
var aspectRatios = []string{"1:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}

var sizeRE = regexp.MustCompile(`^(\d{2,5})\s*[x×]\s*(\d{2,5})$`)

// imageConfig reads size into OpenRouter's image_config.
func imageConfig(size string) (map[string]string, error) {
	s := strings.ToLower(strings.TrimSpace(size))
	switch {
	case s == "":
		return nil, nil
	case s == "1k" || s == "2k" || s == "4k":
		return map[string]string{"image_size": strings.ToUpper(s)}, nil
	case strings.Contains(s, ":"):
		for _, a := range aspectRatios {
			if a == s {
				return map[string]string{"aspect_ratio": a}, nil
			}
		}
	default:
		if m := sizeRE.FindStringSubmatch(s); m != nil {
			w, _ := strconv.ParseFloat(m[1], 64)
			h, _ := strconv.ParseFloat(m[2], 64)
			if w > 0 && h > 0 {
				best, diff := "", math.Inf(1)
				for _, a := range aspectRatios {
					x, y, _ := strings.Cut(a, ":")
					fx, _ := strconv.ParseFloat(x, 64)
					fy, _ := strconv.ParseFloat(y, 64)
					if d := math.Abs(math.Log((w / h) / (fx / fy))); d < diff {
						best, diff = a, d
					}
				}
				return map[string]string{"aspect_ratio": best}, nil
			}
		}
	}
	return nil, imageErr("size must be an aspect ratio (%s), a size such as 1024x1536, or 1K, 2K or 4K", strings.Join(aspectRatios, ", "))
}

// redactKey removes the key, and anything that looks like a secret, from
// a message.
func redactKey(msg, key string) string {
	if key != "" {
		msg = strings.ReplaceAll(msg, key, redact.Redacted)
	}
	msg, _ = Redact(msg)
	return msg
}
