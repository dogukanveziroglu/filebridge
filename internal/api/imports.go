package api

import (
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *server) importSources(r *http.Request) (any, error) {
	all, err := s.Backend.ImportSources(r.Context())
	return list(all), err
}

func (s *server) newImport(r *http.Request) (any, error) {
	var n wire.NewImport
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	i, err := s.Backend.NewImport(r.Context(), n)
	return s.importView(i), err
}

func (s *server) importPreview(r *http.Request) (any, error) {
	i, err := s.Backend.Import(r.PathValue("id"))
	return s.importView(i), err
}

func (s *server) takeOver(r *http.Request) (any, error) {
	var c wire.ImportChoice
	if err := decode(r, &c); err != nil {
		return nil, err
	}
	done, err := s.Backend.TakeOver(r.Context(), r.PathValue("id"), c)
	done.Connections = list(done.Connections)
	return done, err
}

func (s *server) deleteImport(r *http.Request) (any, error) {
	return nil, s.Backend.DeleteImport(r.PathValue("id"))
}

// importView takes secrets out of the texts, and turns nil into empty lists and an empty object.
func (s *server) importView(i wire.Import) wire.Import {
	i.Warnings = s.redacted(i.Warnings)
	entries := make([]wire.ImportEntry, len(i.Entries))
	for n, e := range i.Entries {
		e.Groups, e.Needs, e.LeadsTo, e.BuildsOn, e.Notes = list(e.Groups), list(e.Needs), list(e.LeadsTo), list(e.BuildsOn), append([]wire.ImportNote{}, e.Notes...)
		if e.Options == nil {
			e.Options = map[string]wire.OptionValue{}
		}
		for k := range e.Notes {
			e.Notes[k].Message = s.clean(e.Notes[k].Message)
		}
		entries[n] = e
	}
	i.Entries = entries
	return i
}
