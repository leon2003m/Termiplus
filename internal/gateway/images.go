package gateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"termiplus/internal/dockerapi"
)

// missingImageError means that the host no longer has the image of a policy.
// Workspaces start on demand, so while none runs the image counts as unused
// and "docker image prune -a" deletes it.
type missingImageError struct{ image string }

func (e missingImageError) Error() string {
	return fmt.Sprintf("workspace image %s is missing on the server; pull or build it again", e.image)
}

// homeQuotaError means that the socket proxy refused the home of a workspace:
// Docker sets a quota only when it creates a volume, so a home from before
// HOME_VOLUME_SIZE was set or lowered does not fit the setting.
type homeQuotaError struct{ size string } // the quota of the home, "" for none

func (e homeQuotaError) Error() string {
	has := "has no disk quota, but this server requires one"
	if e.size != "" {
		has = fmt.Sprintf("has a disk quota of %s, which is larger than this server allows", e.size)
	}
	return "the home of this workspace " + has + "; the files are kept, and an administrator must move them to a new home (README, \"Disk quota for home volumes\")"
}

// createError explains a failed container create. Docker answers 404 for a
// missing image, but not only for that, so the image is looked up. volume is
// the home, "" without one.
func (m *manager) createError(ctx context.Context, pol Policy, volume string, err error) error {
	if errors.Is(err, dockerapi.ErrHomeQuota) {
		if v, verr := m.docker.InspectVolume(ctx, volume); verr == nil {
			return homeQuotaError{v.Options["size"]}
		}
	}
	image := m.imageFor(pol)
	if errors.Is(err, dockerapi.ErrNotFound) && m.imageMissing(ctx, image) {
		return missingImageError{image}
	}
	return fmt.Errorf("create container: %w", err)
}

func (m *manager) imageMissing(ctx context.Context, image string) bool {
	_, err := m.docker.ImageID(ctx, image)
	return errors.Is(err, dockerapi.ErrNotFound)
}

// unavailable is the message for a terminal that did not start. Only a missing
// image and an unsuitable home are named; other causes stay in the log.
func unavailable(err error) string {
	var missing missingImageError
	if errors.As(err, &missing) {
		return "terminal unavailable: " + missing.Error()
	}
	var quota homeQuotaError
	if errors.As(err, &quota) {
		return "terminal unavailable: " + quota.Error()
	}
	return "terminal unavailable"
}

// wsUnavailable is the short form for a close frame, which holds 123 bytes.
func wsUnavailable(err error) string {
	if errors.As(err, new(missingImageError)) {
		return "Terminal unavailable: the workspace image is missing on the server"
	}
	if errors.As(err, new(homeQuotaError)) {
		return "Terminal unavailable: the disk quota of the home does not fit; ask an administrator"
	}
	return "Terminal unavailable"
}

// watchImages looks for missing images at startup and then regularly, so the
// log shows the problem before a user meets it.
func (m *manager) watchImages(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	missing := map[string]bool{}
	for {
		m.checkImages(ctx, missing)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkImages logs each image that went missing or came back since the last
// call. missing holds the state between calls.
func (m *manager) checkImages(ctx context.Context, missing map[string]bool) {
	seen := map[string]bool{}
	for _, pol := range m.policies {
		image := m.imageFor(pol)
		if seen[image] {
			continue
		}
		seen[image] = true
		_, err := m.docker.ImageID(ctx, image)
		switch gone := errors.Is(err, dockerapi.ErrNotFound); {
		case gone && !missing[image]:
			missing[image] = true
			log.Printf("WARNING: %s", missingImageError{image})
		case err == nil && missing[image]:
			delete(missing, image)
			log.Printf("workspace image %s is available again", image)
		}
	}
}
