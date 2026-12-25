package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
)

// sizeChoosable reports whether users may choose the desktop size of a policy.
// Temporary desktops keep the policy's size: a changed config hash recreates
// the container and would delete the files of a running chat.
func (m *manager) sizeChoosable(pol Policy) bool {
	return m.sizes != nil && pol.Desktop && !pol.ephemeral()
}

// userPolicy is the policy as it applies to one user: with the desktop size the
// user chose. It is the one place where the choice takes effect. Without a
// choice the policy is unchanged, and so is its config hash.
func (m *manager) userPolicy(userID, policyName string, pol Policy) Policy {
	if userID == specUser || !m.sizeChoosable(pol) {
		return pol
	}
	if size := m.sizes.get(userID, policyName); size != "" {
		pol.DesktopSize = size
	}
	return pol
}

type desktopSizeInfo struct {
	Workspace string `json:"workspace"`
	Chosen    string `json:"chosen"` // "" without a choice
	Default   string `json:"default"`
	Size      string `json:"size"` // effective
	// Restarted: a running workspace was started again with the new size.
	Restarted bool `json:"restarted,omitempty"`
}

func (m *manager) sizeInfo(userID, ws string, pol Policy) desktopSizeInfo {
	return desktopSizeInfo{
		Workspace: ws,
		Chosen:    m.sizes.get(userID, ws),
		Default:   pol.DesktopSize,
		Size:      m.userPolicy(userID, ws, pol).DesktopSize,
	}
}

var errRestartAfterSize = errors.New("the new size is saved, but the workspace could not be restarted; its next use starts it with this size")

// setDesktopSize stores the choice ("" or the policy's size removes it) and
// restarts the workspace if it runs. An unchanged effective size restarts
// nothing.
func (m *manager) setDesktopSize(ctx context.Context, userID, ws, size string) (desktopSizeInfo, error) {
	pol := m.policies[ws]
	if size == pol.DesktopSize {
		size = ""
	}
	name := naming.Container(userID, ws)
	// The name lock waits for a start in progress and keeps two changes in
	// order. It is released before ensure, which takes it itself.
	restart, err := func() (bool, error) {
		l := m.lockFor(name)
		l.Lock()
		defer l.Unlock()
		before := m.userPolicy(userID, ws, pol).DesktopSize
		if err := m.sizes.set(userID, ws, size); err != nil {
			return false, err
		}
		if m.userPolicy(userID, ws, pol).DesktopSize == before {
			return false, nil
		}
		// Forget the cached instance, so the next ensure compares the config
		// hash instead of routing to a container with the old size.
		m.mu.Lock()
		if inst := m.instances[name]; inst != nil && inst.userID == userID {
			delete(m.instances, name)
		}
		m.mu.Unlock()
		ct, err := m.docker.Inspect(ctx, name)
		switch {
		case errors.Is(err, dockerapi.ErrNotFound):
			return false, nil
		case err != nil:
			log.Printf("desktop size %q/%q: %q", userID, ws, err)
			return false, errRestartAfterSize
		}
		return ct.State.Running && ct.Config.Labels[naming.LabelUser] == userID, nil
	}()
	if err != nil {
		return desktopSizeInfo{}, err
	}
	if restart {
		if _, err := m.ensure(ctx, userID, "", ws, pol); err != nil {
			log.Printf("desktop size %q/%q: restart: %q", userID, ws, err)
			return desktopSizeInfo{}, errRestartAfterSize
		}
	}
	info := m.sizeInfo(userID, ws, pol)
	info.Restarted = restart
	return info, nil
}

// serveDesktopSize handles workspaces/<ws>/desktop-size on the control API:
//
//	GET     the chosen, default and effective size
//	POST    {"size":"1920x1080"} choose a size
//	DELETE  back to the policy's size
func (g *Gateway) serveDesktopSize(w http.ResponseWriter, r *http.Request, userID, ws string) {
	pol, ok := g.cfg.Policies[ws]
	switch {
	case !ok:
		httpError(w, http.StatusNotFound, errUnknownWorkspace.Error())
		return
	case g.mgr.sizes == nil:
		httpError(w, http.StatusNotFound, "desktop sizes cannot be chosen on this gateway (no BACKUP_DIR)")
		return
	case !g.mgr.sizeChoosable(pol):
		httpError(w, http.StatusBadRequest, "only a persistent desktop has a size to choose")
		return
	}
	size := ""
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, g.mgr.sizeInfo(userID, ws, pol))
		return
	case http.MethodPost:
		data, err := io.ReadAll(io.LimitReader(r.Body, maxControlBody+1))
		if err != nil || len(data) > maxControlBody {
			httpError(w, http.StatusBadRequest, "could not read body")
			return
		}
		var req struct {
			Size string `json:"size"`
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			httpError(w, http.StatusBadRequest, "invalid request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			httpError(w, http.StatusBadRequest, "invalid request: unexpected data after the JSON value")
			return
		}
		// parseDesktopSize reads "" as the default; here a size is required.
		if _, _, err := parseDesktopSize(req.Size); err != nil || req.Size == "" {
			httpError(w, http.StatusBadRequest, "size must look like 1920x1080, width 1024..2560, height 720..1600, both even")
			return
		}
		size = req.Size
	case http.MethodDelete:
	default:
		methodNotAllowed(w, "GET, POST, DELETE")
		return
	}
	// A started change finishes, as in finishPost.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Hour)
	defer cancel()
	info, err := g.mgr.setDesktopSize(ctx, userID, ws, size)
	switch {
	case errors.Is(err, errRestartAfterSize):
		httpError(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, errSizesBroken), errors.Is(err, errSizesFull):
		httpError(w, http.StatusConflict, "size not saved: "+err.Error())
	case err != nil:
		log.Printf("desktop size %q/%q: %q", userID, ws, err)
		httpError(w, http.StatusInternalServerError, errInternalText)
	default:
		log.Printf("desktop size of %q/%q is now %q (restarted %t)", userID, ws, info.Size, info.Restarted)
		writeJSON(w, http.StatusOK, info)
	}
}
