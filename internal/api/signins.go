package api

import (
	"context"
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// SignIns are those to SSH servers that want something from a person, such as a one-time code. A client begins one only when somebody has just
// asked for it. Each call returns how far the sign-in is, and waits up to two seconds for news. The errors are not_found if it is long over, and
// changed if the question is.
type SignIns interface {
	// SignIn begins a sign-in to the server of a connection, or joins the one that is on its way.
	SignIn(ctx context.Context, connection string) (wire.ServerSignIn, error)
	SignInNow(ctx context.Context, id string) (wire.ServerSignIn, error)
	// AnswerSignIn sends the answers to the server and keeps them nowhere. They must not get into a log or an error.
	AnswerSignIn(ctx context.Context, id string, a wire.SignInAnswer) (wire.ServerSignIn, error)
	EndSignIn(id string) error
}

func (s *server) signInRoutes() []route {
	const ok = http.StatusOK
	return []route{
		{pattern: "POST /v1/connections/{id}/sign-in", status: ok, handle: s.signIn},
		{pattern: "GET /v1/sign-ins/{id}", status: ok, handle: s.signInNow},
		{pattern: "POST /v1/sign-ins/{id}/answer", status: ok, handle: s.answerSignIn, body: true},
		{pattern: "DELETE /v1/sign-ins/{id}", status: http.StatusNoContent, handle: s.endSignIn},
	}
}

func (s *server) signIn(r *http.Request) (any, error) {
	return s.signInView(s.Backend.SignIn(r.Context(), r.PathValue("id")))
}

func (s *server) signInNow(r *http.Request) (any, error) {
	return s.signInView(s.Backend.SignInNow(r.Context(), r.PathValue("id")))
}

func (s *server) answerSignIn(r *http.Request) (any, error) {
	var a wire.SignInAnswer
	if err := decode(r, &a); err != nil {
		return nil, err
	}
	return s.signInView(s.Backend.AnswerSignIn(r.Context(), r.PathValue("id"), a))
}

func (s *server) endSignIn(r *http.Request) (any, error) {
	return nil, s.Backend.EndSignIn(r.PathValue("id"))
}

// signInView takes secrets out of what the server has said.
func (s *server) signInView(now wire.ServerSignIn, err error) (wire.ServerSignIn, error) {
	now.Title, now.Text, now.Said, now.Error = s.clean(now.Title), s.clean(now.Text), s.clean(now.Said), s.reason(now.Error)
	questions := make([]wire.SignInQuestion, len(now.Questions))
	for i, q := range now.Questions {
		questions[i] = wire.SignInQuestion{Text: s.clean(q.Text), Echo: q.Echo}
	}
	now.Questions = questions
	return now, err
}
