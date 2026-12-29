package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Volumes are the folders of connections that this computer shows. The errors are wire.Errors, not_found for an unknown id.
type Volumes interface {
	// List returns all of them, by name.
	List(ctx context.Context) ([]wire.Volume, error)
	Get(ctx context.Context, id string) (wire.Volume, error)
	// Create makes a volume that is off.
	Create(ctx context.Context, n wire.NewVolume) (wire.Volume, error)
	Change(ctx context.Context, id string, c wire.VolumeChange) (wire.Volume, error)
	// Remove is in_use while the volume is not off.
	Remove(ctx context.Context, id string) error
	// Mount returns when programs can use the folder. It is no error if they could before.
	Mount(ctx context.Context, id string) (wire.Volume, error)
	// Unmount returns when nothing is mounted there any more, also if nothing was. in_use names the programs that are in the way, but not
	// with force.
	Unmount(ctx context.Context, id string, force bool) (wire.Volume, error)
	// Subscribe calls changed after a volume has changed, but at most four times a second for each one, and removed after one was
	// removed. The calls come one after the other.
	Subscribe(changed func(wire.Volume), removed func(id string))
}

const volumePath = "/v1/volumes/{id}"

func (s *server) volumeRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "GET /v1/volumes", status: ok, handle: s.volumes},
		{pattern: "POST /v1/volumes", status: http.StatusCreated, handle: s.createVolume, body: true},
		{pattern: "GET " + volumePath, status: ok, handle: s.oneVolume(s.Volumes.Get)},
		{pattern: "PATCH " + volumePath, status: ok, handle: s.changeVolume, body: true},
		{pattern: "DELETE " + volumePath, status: http.StatusNoContent, handle: s.removeVolume},
		{pattern: "POST " + volumePath + "/mount", status: ok, handle: s.oneVolume(s.Volumes.Mount)},
		{pattern: "POST " + volumePath + "/unmount", status: ok, handle: s.unmountVolume, body: true},
	}
}

func (s *server) volumes(r *http.Request) (any, error) {
	all, err := s.Volumes.List(r.Context())
	views := make([]wire.Volume, len(all))
	for i, v := range all {
		views[i] = s.volume(v)
	}
	return views, err
}

func (s *server) createVolume(r *http.Request) (any, error) {
	var n wire.NewVolume
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	v, err := s.Volumes.Create(r.Context(), n)
	return s.volume(v), err
}

func (s *server) changeVolume(r *http.Request) (any, error) {
	var c wire.VolumeChange
	if err := decode(r, &c); err != nil {
		return nil, err
	}
	v, err := s.Volumes.Change(r.Context(), r.PathValue("id"), c)
	return s.volume(v), err
}

func (s *server) removeVolume(r *http.Request) (any, error) {
	return nil, s.Volumes.Remove(r.Context(), r.PathValue("id"))
}

func (s *server) unmountVolume(r *http.Request) (any, error) {
	var how wire.Unmount
	if err := decode(r, &how); err != nil {
		return nil, err
	}
	v, err := s.Volumes.Unmount(r.Context(), r.PathValue("id"), how.Force)
	return s.volume(v), err
}

// oneVolume makes the handler for a call that needs only an id and returns the volume.
func (s *server) oneVolume(call func(ctx context.Context, id string) (wire.Volume, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		v, err := call(r.Context(), r.PathValue("id"))
		return s.volume(v), err
	}
}

// volume is v as clients may see it.
func (s *server) volume(v wire.Volume) wire.Volume {
	v.Reason, v.Warnings = s.reason(v.Reason), s.redacted(v.Warnings)
	return v
}
