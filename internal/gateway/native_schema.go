package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
)

// schemaLimit bounds the schema body that is decoded. Open Terminal 0.16.0
// served a schema of about 24 KiB (40 KiB pretty-printed), measured from the
// terminal image on 2026-11-10; the desktop operations add a few KiB. 512 KiB
// keeps a margin of over 10x. Larger bodies pass through unmodified.
const schemaLimit = 512 << 10

// schemaSlot admits one decode/re-encode at a time across the gateway. It is
// never held across network I/O.
var schemaSlot = make(chan struct{}, 1)

// schemaDecodeHook, when set by tests, runs while the slot is held.
var schemaDecodeHook func()

// describeDesktopActions fills upstream's missing conditional field descriptions.
// The endpoint, payload and validation stay native; models otherwise confuse
// click/move coordinates with the optional drag destination and repeatedly get 422.
// The Linux Desktop's screenshot has the size of the workspace's policy
// (desktop_size; the image smoke test checks it). Make the pixel scale explicit for vision models
// that otherwise supply normalized 0..1000 points and repeatedly get HTTP 400.
// With anySize each user has their own screen size, so the text names none.
func describeDesktopActions(response *http.Response, size string, anySize bool) error {
	width, height, err := parseDesktopSize(size)
	if err != nil {
		return fmt.Errorf("native schema annotation: %w", err)
	}
	return rewriteTerminalJSON(response, func(body []byte) ([]byte, error) {
		return annotateSchema(body, width, height, anySize)
	})
}

// describeDesktopScreen appends the user's screen size to the prompt of
// GET /system ({"prompt": "..."}). Anything else passes through unchanged.
func describeDesktopScreen(response *http.Response, size string) error {
	width, height, err := parseDesktopSize(size)
	if err != nil {
		return fmt.Errorf("system prompt annotation: %w", err)
	}
	return rewriteTerminalJSON(response, func(body []byte) ([]byte, error) {
		var document map[string]json.RawMessage
		var prompt *string
		if json.Unmarshal(body, &document) != nil || json.Unmarshal(document["prompt"], &prompt) != nil || prompt == nil {
			return nil, nil
		}
		text := fmt.Sprintf("The screen of this Linux desktop is %dx%d pixels. Valid desktop coordinates are x=0..%d and y=0..%d. Convert a normalized 0..1000 point (u,v) to pixel (round(u*%d/1000),round(v*%d/1000)). If the latest screenshot has another size, use the size of the screenshot.",
			width, height, width-1, height-1, width, height)
		if *prompt != "" {
			text = *prompt + "\n\n" + text
		}
		encoded, err := json.Marshal(text)
		if err != nil {
			return nil, err
		}
		document["prompt"] = encoded
		return json.Marshal(document)
	})
}

// rewriteTerminalJSON replaces a terminal's JSON answer with rewrite's result;
// a nil result keeps the body. Error answers, compressed and oversized bodies
// pass through unchanged.
func rewriteTerminalJSON(response *http.Response, rewrite func([]byte) ([]byte, error)) error {
	if response.StatusCode != http.StatusOK || (response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity") {
		return nil
	}
	// The body is attacker-controlled (a user's container can replace the Open
	// Terminal server). Two limits, so one hostile instance can only hurt itself:
	// a per-instance slot (keyed by the upstream address) is taken before the
	// body is read, so an instance has at most one buffer and its waiters hold
	// none; a trickling upstream stalls only its own /openapi.json. The
	// gateway-wide schemaSlot then covers only the CPU-bound decode of the fully
	// buffered body. A waiter gives up with its request, which the proxy
	// ErrorHandler turns into 502 (passing it through unannotated would hand
	// models a schema without the coordinate guidance, silently).
	ctx := context.Background()
	host := ""
	if response.Request != nil {
		ctx = response.Request.Context()
		if response.Request.URL != nil {
			host = response.Request.URL.Host
		}
	}
	release, err := acquireInstanceSlot(ctx, host)
	if err != nil {
		return fmt.Errorf("native schema annotation: %w", err)
	}
	handedOver := false
	defer func() {
		if !handedOver {
			release()
		}
	}()
	body, err := io.ReadAll(io.LimitReader(response.Body, schemaLimit+1))
	if err != nil {
		return fmt.Errorf("read native schema: %w", err)
	}
	if len(body) > schemaLimit {
		// The buffered prefix is replayed to the client, so keep only the
		// instance slot until it has been handed over (or the body is closed).
		upstream := response.Body
		response.Body = &schemaBody{Reader: &schemaPrefix{prefix: bytes.NewReader(body), rest: upstream, release: release}, Closer: closeFunc(func() error { release(); return upstream.Close() })}
		handedOver = true
		return nil
	}
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	select {
	case schemaSlot <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("native schema annotation: %w", ctx.Err())
	}
	defer func() { <-schemaSlot }()
	if schemaDecodeHook != nil {
		schemaDecodeHook()
	}
	updated, err := rewrite(body)
	if err != nil {
		return fmt.Errorf("rewrite terminal answer: %w", err)
	}
	if updated == nil {
		return nil
	}
	response.Body = io.NopCloser(bytes.NewReader(updated))
	response.ContentLength = int64(len(updated))
	response.Header.Set("Content-Length", strconv.Itoa(len(updated)))
	response.Header.Del("ETag")
	response.Header.Del("Content-MD5")
	return nil
}

// annotateSchema adds the desktop guidance to the OpenAPI document. It returns
// nil for a body that is not a JSON object.
func annotateSchema(body []byte, width, height int, anySize bool) ([]byte, error) {
	var document map[string]any
	if json.Unmarshal(body, &document) != nil {
		return nil, nil
	}
	object := func(value any) map[string]any {
		result, _ := value.(map[string]any)
		return result
	}
	components := object(document["components"])
	schemas := object(components["schemas"])
	paths := object(document["paths"])
	desktop := object(paths["/desktop/manage"])
	fields := object(desktopActionSchema(schemas, object(desktop["post"]))["properties"])
	descriptions := map[string]string{
		"action": "click, double_click, move and drag REQUIRE both x and y. Drag ALSO requires to_x and to_y. Type requires text; key requires key.",
		"x":      fmt.Sprintf("REQUIRED for click, double_click, move and drag: raw horizontal PIXEL coordinate, 0..%d on this %dx%d Linux desktop. Convert a normalized 0..1000 point u to round(u*%d/1000). For move this is the destination; for drag this is the start.", width-1, width, height, width),
		"y":      fmt.Sprintf("REQUIRED for click, double_click, move and drag: raw vertical PIXEL coordinate, 0..%d on this %dx%d Linux desktop. Convert a normalized 0..1000 point v to round(v*%d/1000). The bottom panel is near y=%d. For move this is the destination; for drag this is the start.", height-1, width, height, height, height-25),
		"to_x":   "Drag destination X ONLY. For click, double_click or move use x instead; to_x does not provide their required coordinate.",
		"to_y":   "Drag destination Y ONLY. For click, double_click or move use y instead; to_y does not provide their required coordinate.",
		"text":   "Required when action is type: literal text to paste.",
	}
	// The example converts the normalized point (500,960), rounding half up.
	coordinates := fmt.Sprintf("This Linux desktop returns %dx%d screenshots. Use RAW PIXELS: x=0..%d, y=0..%d, NOT normalized 0..1000 points. Convert normalized (u,v) to (round(u*%d/1000),round(v*%d/1000)); for example (500,960) becomes pixel (%d,%d). Recalculate after an out-of-bounds error; do not repeat the failed coordinates.",
		width, height, width-1, height-1, width, height, (500*width+500)/1000, (960*height+500)/1000)
	if anySize {
		descriptions["x"] = "REQUIRED for click, double_click, move and drag: raw horizontal PIXEL coordinate, 0..width-1 of the latest screenshot; the system prompt names the size of this desktop. Convert a normalized 0..1000 point u to round(u*width/1000). For move this is the destination; for drag this is the start."
		descriptions["y"] = "REQUIRED for click, double_click, move and drag: raw vertical PIXEL coordinate, 0..height-1 of the latest screenshot; the system prompt names the size of this desktop. Convert a normalized 0..1000 point v to round(v*height/1000). The bottom panel is near y=height-25. For move this is the destination; for drag this is the start."
		coordinates = "Use the pixel size of the latest screenshot; the system prompt names the size of this desktop. Use RAW PIXELS: x=0..width-1, y=0..height-1, NOT normalized 0..1000 points. Convert normalized (u,v) to (round(u*width/1000),round(v*height/1000)). Example only, for a 1600x900 screenshot: (500,960) becomes pixel (800,864). Recalculate after an out-of-bounds error; do not repeat the failed coordinates."
	}
	for field, description := range descriptions {
		if property := object(fields[field]); property != nil {
			property["description"] = description
		}
	}
	if operation := object(desktop["post"]); operation != nil {
		original, _ := operation["description"].(string)
		operation["description"] = coordinates + "\nCoordinate fields: click, double_click and move require x AND y (not to_x/to_y). Example move: {\"method\":\"update\",\"actions\":[{\"action\":\"move\",\"x\":20,\"y\":20}]}. Example click: {\"method\":\"update\",\"actions\":[{\"action\":\"click\",\"x\":500,\"y\":400}]}. Drag requires x/y for the start AND to_x/to_y for the destination. Coordinates refer to the latest screenshot. If the latest screenshot has another size than stated here, use the size of the screenshot.\n\n" + original
	}
	updated, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode native schema: %w", err)
	}
	return updated, nil
}

// desktopActionSchema finds the schema of one desktop action. Open Terminal
// defines an Action model for the desktop and another for the browser, so
// FastAPI names the components after their module and the plain name is not
// stable. The operation's request body names the right component: its
// ManageDesktopRequest has an optional "actions" array of Action, which the
// schema writes as anyOf array or null. The component names are only a
// fallback. A missing schema returns nil; the caller still edits the operation
// description.
func desktopActionSchema(schemas, operation map[string]any) map[string]any {
	object := func(value any) map[string]any {
		result, _ := value.(map[string]any)
		return result
	}
	resolve := func(node map[string]any) map[string]any {
		ref, _ := node["$ref"].(string)
		const prefix = "#/components/schemas/"
		if len(ref) > len(prefix) && ref[:len(prefix)] == prefix {
			return object(schemas[ref[len(prefix):]])
		}
		return nil
	}
	body := object(object(object(object(operation["requestBody"])["content"])["application/json"])["schema"])
	if request := resolve(body); request != nil {
		actions := object(object(request["properties"])["actions"])
		variants, _ := actions["anyOf"].([]any)
		for _, variant := range append(variants, any(actions)) {
			if action := resolve(object(object(variant)["items"])); action != nil {
				return action
			}
		}
	}
	if action := object(schemas["open_terminal__desktop__router__Action"]); action != nil {
		return action
	}
	return object(schemas["Action"])
}

type schemaBody struct {
	io.Reader
	io.Closer
}

type closeFunc func() error

func (f closeFunc) Close() error { return f() }

// schemaPrefix replays a buffered prefix, then the rest of the body, and
// releases the slot as soon as the prefix is drained. The drained prefix is
// dropped before the release, so a stalled rest of the body does not keep its
// buffer alive while the instance buffers its next schema.
type schemaPrefix struct {
	prefix  *bytes.Reader
	rest    io.Reader
	release func()
}

func (p *schemaPrefix) Read(b []byte) (int, error) {
	if p.prefix != nil {
		n, _ := p.prefix.Read(b)
		if p.prefix.Len() == 0 {
			p.prefix = nil
			p.release()
		}
		return n, nil
	}
	return p.rest.Read(b)
}

type instanceSlot struct {
	slot chan struct{}
	refs int
}

var (
	instanceSlotsMu sync.Mutex
	instanceSlots   = map[string]*instanceSlot{}
)

// acquireInstanceSlot admits one schema buffer per upstream address. Entries
// are refcounted and removed when unused. The returned release is idempotent.
func acquireInstanceSlot(ctx context.Context, host string) (func(), error) {
	instanceSlotsMu.Lock()
	entry := instanceSlots[host]
	if entry == nil {
		entry = &instanceSlot{slot: make(chan struct{}, 1)}
		instanceSlots[host] = entry
	}
	entry.refs++
	instanceSlotsMu.Unlock()
	drop := func() {
		instanceSlotsMu.Lock()
		if entry.refs--; entry.refs == 0 {
			delete(instanceSlots, host)
		}
		instanceSlotsMu.Unlock()
	}
	select {
	case entry.slot <- struct{}{}:
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-entry.slot
			drop()
		})
	}, nil
}
