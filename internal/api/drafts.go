package api

import (
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *server) newDraft(r *http.Request) (any, error) {
	var n wire.NewDraft
	if err := decode(r, &n); err != nil {
		return nil, err
	}
	d, err := s.Backend.CreateDraft(r.Context(), n)
	return s.draftView(d), err
}

func (s *server) draft(r *http.Request) (any, error) {
	d, err := s.Backend.Draft(r.PathValue("id"))
	return s.draftView(d), err
}

func (s *server) answerDraft(r *http.Request) (any, error) {
	var a wire.DraftAnswer
	if err := decode(r, &a); err != nil {
		return nil, err
	}
	d, err := s.Backend.AnswerDraft(r.Context(), r.PathValue("id"), a)
	return s.draftView(d), err
}

func (s *server) pasteAddress(r *http.Request) (any, error) {
	var a wire.DraftAddress
	if err := decode(r, &a); err != nil {
		return nil, err
	}
	d, err := s.Backend.PasteAddress(r.Context(), r.PathValue("id"), a)
	return s.draftView(d), err
}

func (s *server) retryDraft(r *http.Request) (any, error) {
	var a wire.DraftStep
	if err := decode(r, &a); err != nil {
		return nil, err
	}
	d, err := s.Backend.RetryDraft(r.Context(), r.PathValue("id"), a)
	return s.draftView(d), err
}

func (s *server) deleteDraft(r *http.Request) (any, error) {
	return nil, s.Backend.DeleteDraft(r.PathValue("id"))
}

// draftView takes secrets out of the texts of a provider. The address of a sign-in stays as it is: the state in it is a
// secret, but the browser needs it.
func (s *server) draftView(d wire.Draft) wire.Draft {
	d.Error, d.Note = s.reason(d.Error), s.clean(d.Note)
	if d.Question != nil {
		q := *d.Question
		q.Title, q.Help = s.clean(q.Title), s.clean(q.Help)
		q.Choices = list(q.Choices)
		d.Question = &q
	}
	if d.SignIn != nil {
		in := *d.SignIn
		in.OwnServers = list(in.OwnServers)
		d.SignIn = &in
	}
	return d
}
