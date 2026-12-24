package prohttp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ArturSaleev/MCPBox/internal/models"
)

func TestClaudeOAuthAndChatGPTCoexist(t *testing.T) {
	srv, db := newOAuthTestServer(t)
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	exec := func(q string, args ...any) {
		t.Helper()
		if err := db.Exec(q, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO projects(name,token,bearer_auth_enabled,bearer_token) VALUES ('second','other',1,'other-secret')")
	const insert = "INSERT INTO project_oauth_clients(project_id,name,redirect_uri,token,is_enabled) VALUES (?,?,?,?,1)"
	exec(insert, 1, "chatgpt", models.ClaudeCallback, "first-secret")
	exec(insert, 2, "chatgpt", models.ClaudeCallback, "second-secret")
	exec(insert, 1, "Anna", models.ClaudeCallback, "anna-secret")
	verifier := strings.Repeat("v", 50)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	authorize := func(id, cb, resource string) string {
		t.Helper()
		q := url.Values{"client_id": {id}, "redirect_uri": {cb}, "response_type": {"code"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"opaque"}}
		if resource != "" {
			q.Set("resource", resource)
		}
		res, err := client.Get(srv.URL + "/oauth/authorize?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 302 {
			return ""
		}
		loc, err := res.Location()
		if err != nil {
			t.Fatal(err)
		}
		if loc.Query().Get("state") != "opaque" || "https://"+loc.Host+loc.Path != cb {
			t.Fatal("callback or state mismatch")
		}
		return loc.Query().Get("code")
	}
	exchange := func(id, code, secret, resource string) string {
		t.Helper()
		form := url.Values{"grant_type": {"authorization_code"}, "redirect_uri": {models.ClaudeCallback}, "code": {code}, "code_verifier": {verifier}}
		if resource != "" {
			form.Set("resource", resource)
		}
		req, err := http.NewRequest("POST", srv.URL+"/oauth/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(id, secret)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return ""
		}
		var payload struct {
			Access string `json:"access_token"`
		}
		if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return payload.Access
	}
	id := models.ClaudeClientID(1)
	cb := models.ClaudeCallback
	other := srv.URL + "/mcp/other"
	resource := srv.URL + "/mcp/project-token"
	if authorize(id, cb, other) != "" || authorize(id, cb, "invalid") != "" || authorize(id, "https://example.org/cb", resource) != "" || authorize("unknown", cb, "") != "" {
		t.Fatal("invalid binding accepted")
	}
	code := authorize(id, cb, "")
	if code == "" || exchange(id, code, "second-secret", "") != "" || exchange(id, code, "first-secret", other) != "" || exchange(id, code, "first-secret", resource) != "first-secret" || exchange(id, code, "first-secret", "") != "" {
		t.Fatal("Claude exchange, isolation or replay check failed")
	}
	second := models.ClaudeClientID(2)
	if exchange(second, authorize(second, cb, other), "second-secret", "") != "second-secret" {
		t.Fatal("explicit resource")
	}
	anna := models.ClaudeClientID(3)
	pending := authorize(anna, cb, "")
	exec("UPDATE project_oauth_clients SET is_enabled=0 WHERE id=3")
	if pending == "" || authorize(anna, cb, "") != "" || exchange(anna, pending, "anna-secret", "") != "" {
		t.Fatal("disabled connection accepted")
	}
	chatCallback := "https://chatgpt.com/connector/oauth/test"
	for _, secret := range []string{"project-bearer-secret", "named-chat-secret"} {
		if secret == "named-chat-secret" {
			exec(insert, 1, "chatgpt-user", chatCallback, secret)
		}
		name := "chatgpt"
		if secret == "named-chat-secret" {
			name = "chatgpt-user"
		}
		chatCode := authorize(name, chatCallback, resource)
		if chatCode == "" {
			t.Fatal("ChatGPT authorization failed")
		}
		res, err := client.PostForm(srv.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "redirect_uri": {chatCallback}, "client_id": {name}, "client_secret": {secret}, "code": {chatCode}, "code_verifier": {verifier}})
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal("ChatGPT exchange failed")
		}
	}
}
