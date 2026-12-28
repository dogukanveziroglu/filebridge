package testcloud

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// signInPage is the page on which the user signs in. This user says yes at once, or no.
func (c *Cloud) signInPage(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	back, err := url.Parse(r.Form.Get("redirect_uri"))
	if err != nil || back.Host == "" {
		http.Error(w, "the redirect_uri is wrong", http.StatusBadRequest)
		return
	}
	q := url.Values{"state": {r.Form.Get("state")}}
	if c.now.Deny != "" {
		q.Set("error", c.now.Deny)
		q.Set("error_description", "The user said no")
	} else {
		c.count++
		code := fmt.Sprintf("code-%d", c.count)
		c.challenges[code] = r.Form.Get("code_challenge")
		q.Set("code", code)
	}
	switch {
	case strings.Contains(r.Host, "pcloud"):
		q.Set("hostname", "eapi.pcloud.com")
	case strings.Contains(r.Host, "sharefile"):
		q.Set("subdomain", "acme")
		q.Set("apicp", "sf-api.com")
	}
	back.RawQuery = q.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// tokenServer gives out tokens for a code or for a refresh token.
func (c *Cloud) tokenServer(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	hold := c.now.Hold
	c.mu.Unlock()
	if hold != nil {
		<-hold
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.now.Redirect != "":
		http.Redirect(w, r, c.now.Redirect, http.StatusTemporaryRedirect) // with the same content
		return
	case c.now.Down:
		answer(w, http.StatusServiceUnavailable, object{"error": "temporarily_unavailable"})
		return
	case c.now.Refuse != "":
		answer(w, http.StatusUnauthorized, object{"error": c.now.Refuse, "error_description": c.now.Description})
		return
	}
	if _, secret, _ := r.BasicAuth(); c.now.ClientSecret != "" && cmp.Or(r.Form.Get("client_secret"), secret) != c.now.ClientSecret {
		answer(w, http.StatusUnauthorized, object{"error": "invalid_client"})
		return
	}
	grant := r.Form.Get("grant_type")
	switch grant {
	case "password": // Jottacloud, with the login token of the user
	case "authorization_code":
		code := r.Form.Get("code")
		challenge, known := c.challenges[code]
		delete(c.challenges, code)
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !known || challenge != "" && challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			answer(w, http.StatusBadRequest, object{"error": "invalid_grant", "error_description": "The code is wrong"})
			return
		}
		c.now.Withdrawn = false
	case "refresh_token":
		if c.now.Withdrawn || r.Form.Get("refresh_token") != c.refresh {
			answer(w, http.StatusBadRequest, object{"error": "invalid_grant", "error_description": "The refresh token has expired"})
			return
		}
	default:
		answer(w, http.StatusBadRequest, object{"error": "unsupported_grant_type"})
		return
	}
	if c.now.SameToken {
		c.access["access-same"] = true
		answer(w, http.StatusOK, object{"access_token": "access-same", "token_type": "Bearer"})
		return
	}
	c.count++
	access := fmt.Sprintf("access-%d", c.count)
	c.access[access] = true
	if grant != "refresh_token" || c.now.Rotate {
		c.refresh = fmt.Sprintf("refresh-%d", c.count)
	}
	answer(w, http.StatusOK, object{"access_token": access, "refresh_token": c.refresh, "token_type": "Bearer", "expires_in": 3600})
}

// refuseToken says in the way of each service that it does not know the token.
func refuseToken(w http.ResponseWriter, host string) {
	switch {
	case strings.HasSuffix(host, "googleapis.com"):
		answer(w, http.StatusUnauthorized, object{"error": object{
			"code": 401, "message": "Request had invalid authentication credentials.", "status": "UNAUTHENTICATED",
		}})
	case strings.HasSuffix(host, "dropboxapi.com"):
		answer(w, http.StatusUnauthorized, object{"error_summary": "invalid_access_token/..", "error": object{".tag": "invalid_access_token"}})
	case strings.HasSuffix(host, "box.com"):
		w.Header().Set("WWW-Authenticate", `Bearer realm="Service", error="invalid_token"`)
		w.WriteHeader(http.StatusUnauthorized)
	case strings.HasSuffix(host, "pcloud.com"):
		answer(w, http.StatusOK, object{"result": 2094, "error": "Invalid 'access_token' provided."})
	case strings.HasPrefix(host, "workdrive.zoho"):
		answer(w, http.StatusUnauthorized, object{"errors": []object{{"id": "F7003", "title": "Invalid OAuth token."}}})
	default:
		answer(w, http.StatusUnauthorized, object{"error": object{"code": "InvalidAuthenticationToken", "message": "The token is not valid."}})
	}
}

// service has just enough of each service for the questions after the sign-in, and OneDrive has a folder with one file.
func (c *Cloud) service(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	c.mu.Lock()
	now := c.now
	if path == "/v1.0/sites" {
		c.searched = r.Form.Get("search")
	}
	c.mu.Unlock()
	var body any
	switch {
	case r.Host == "graph.microsoft.com" && strings.HasSuffix(path, "/content"):
		_, _ = io.WriteString(w, "hello")
		return
	case r.Host == "graph.microsoft.com":
		body = oneDrive(path, now.NoSites || r.Form.Get("search") == "nothing")
	case path == "/drive/v3/drives":
		drives := []object{{"id": "team1", "name": "Marketing"}, {"id": "team2", "name": "Sales"}}
		if now.NoSharedDrives {
			drives = []object{}
		}
		body = object{"drives": drives}
	case path == "/drive/v3/files":
		body = object{"files": []object{}}
	case strings.HasPrefix(path, "/drive/v3/files/"):
		body = object{"id": "rootid", "name": "My Drive", "mimeType": "application/vnd.google-apps.folder"}
	case strings.HasPrefix(r.Host, "workdrive.zoho"):
		body = zoho(path)
	}
	if body == nil {
		answer(w, http.StatusNotFound, object{"error": object{"code": "itemNotFound", "message": "the fake cloud has no " + r.Host + path}})
		return
	}
	answer(w, http.StatusOK, body)
}

func oneDrive(path string, noSites bool) any {
	parent := object{"driveId": "drive1", "id": "root1", "driveType": "personal"}
	hello := object{
		"id": "f1", "name": "hello.txt", "size": 5, "file": object{"mimeType": "text/plain"}, "parentReference": parent,
		"fileSystemInfo": object{"lastModifiedDateTime": "2026-01-02T03:04:05Z"},
	}
	switch {
	case path == "/v1.0/sites":
		if noSites {
			return object{"value": []object{}}
		}
		return object{"value": []object{
			{"id": "s1,a,b", "displayName": "Team", "webUrl": "https://example.sharepoint.com/sites/team"},
			{"id": "s2", "displayName": "People", "webUrl": "https://example.sharepoint.com/sites/people"},
		}}
	case strings.HasSuffix(path, "/drives"):
		return object{"value": []object{
			{"id": "drive1", "name": "Documents", "driveType": "personal"},
			{"id": "drive2", "name": "Photos, 2026", "driveType": "business"},
		}}
	case path == "/v1.0/me/drive":
		return object{"id": "drive1", "name": "Documents", "driveType": "personal"}
	case strings.HasPrefix(path, "/v1.0/drives/") && strings.HasSuffix(path, "/children"):
		return object{"value": []object{hello}}
	case strings.HasSuffix(path, "hello.txt"), strings.HasSuffix(path, "/items/f1"):
		return hello
	case strings.HasPrefix(path, "/v1.0/drives/"):
		return object{"id": "root1", "name": "root", "webUrl": "https://onedrive.example/x", "folder": object{"childCount": 1}, "parentReference": parent}
	}
	return nil
}

func zoho(path string) any {
	name := func(id, name string) object { return object{"id": id, "attributes": object{"name": name}} }
	switch {
	case strings.HasSuffix(path, "/users/me"):
		return object{"data": object{"id": "u1", "attributes": object{"edition": "TEAM"}}}
	case strings.HasSuffix(path, "/teams"):
		return object{"data": []object{name("t1", "Acme"), name("t2", "Private")}}
	case strings.HasSuffix(path, "/currentuser"):
		return object{"data": object{"id": "tu1"}}
	case strings.HasSuffix(path, "/workspaces"):
		return object{"data": []object{name("w1", "Plans")}}
	case strings.HasSuffix(path, "/privatespace"):
		return object{"data": []object{name("p1", "My Space")}}
	}
	return nil
}
