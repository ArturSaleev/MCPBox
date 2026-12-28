package prohttp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ArturSaleev/MCPBox/app"
	"github.com/ArturSaleev/MCPBox/internal/models"
	"github.com/ArturSaleev/MCPBox/internal/proauth"
	"github.com/ArturSaleev/MCPBox/internal/storage"
	"gorm.io/gorm"
)

const chatGPTOAuthCodeTTL = 10 * time.Minute

type projectOAuthRecord struct {
	ID                uint
	Name              string
	Token             string
	BearerAuthEnabled bool
	BearerToken       string
	OAuthRedirectURI  string `gorm:"column:oauth_redirect_uri"`
}

type projectOAuthClientRecord struct {
	ID          uint
	ProjectID   uint
	Name        string
	RedirectURI string
	Token       string
	IsEnabled   bool
}

type chatGPTOAuthCode struct {
	Code                 string
	ProjectToken         string
	ProjectOAuthClientID uint
	ClientID             string
	RedirectURI          string
	Resource             string
	Scope                string
	CodeChallenge        string
	CodeChallengeMethod  string
	ExpiresAt            time.Time
}

var chatGPTOAuthCodes = struct {
	sync.Mutex
	items map[string]chatGPTOAuthCode
}{
	items: make(map[string]chatGPTOAuthCode),
}

func registerChatGPTOAuthRoutes(runtime *app.RuntimeContext, mux *http.ServeMux) {
	protectedResourceHandler := func(w http.ResponseWriter, r *http.Request) {
		resource := strings.TrimSpace(r.URL.Query().Get("resource"))
		if resource == "" {
			wellKnownSuffix := strings.TrimPrefix(r.URL.EscapedPath(), "/.well-known/oauth-protected-resource")
			if strings.Trim(wellKnownSuffix, "/") != "" {
				resource = requestOrigin(r) + wellKnownSuffix
			}
		}

		projectToken := projectTokenFromOAuthResource(resource)
		project, err := loadProjectOAuthRecord(r.Context(), runtime, projectToken)
		if err != nil {
			proauth.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "project lookup failed"})
			return
		}
		// Protected-resource metadata must only be advertised for a project that
		// actually requires a bearer token. Returning generic metadata here makes
		// clients such as LibreChat incorrectly force OAuth for public MCP projects.
		if project == nil || !project.BearerAuthEnabled || strings.TrimSpace(project.BearerToken) == "" {
			http.NotFound(w, r)
			return
		}

		proauth.WriteJSON(w, http.StatusOK, map[string]any{
			"resource":                              resource,
			"authorization_servers":                 []string{requestOrigin(r)},
			"bearer_methods_supported":              []string{"header"},
			"resource_documentation":                requestOrigin(r) + "/",
			"scopes_supported":                      []string{"mcp:connect"},
			"mcpboxpro_project_oauth_token_hint":    "Create a named OAuth connection in MCPBox and use its generated token as the OAuth client secret in ChatGPT.",
			"mcpboxpro_project_oauth_resource_hint": "Use the public MCP URL, for example https://example.ngrok.app/mcp/<project-token>.",
		})
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", protectedResourceHandler)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/", protectedResourceHandler)

	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		origin := requestOrigin(r)
		proauth.WriteJSON(w, http.StatusOK, map[string]any{
			"issuer":                                             origin,
			"authorization_endpoint":                             origin + "/oauth/authorize",
			"token_endpoint":                                     origin + "/oauth/token",
			"response_types_supported":                           []string{"code"},
			"grant_types_supported":                              []string{"authorization_code"},
			"code_challenge_methods_supported":                   []string{"S256"},
			"token_endpoint_auth_methods_supported":              []string{"client_secret_basic", "client_secret_post"},
			"scopes_supported":                                   []string{"mcp:connect"},
			"client_id_metadata_document_supported":              false,
			"authorization_response_iss_parameter_supported":     true,
			"mcpboxpro_predefined_oauth_client_secret_supported": true,
		})
	})

	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		authorizeDetail := map[string]any{
			"stage":                 "authorize",
			"response_type":         strings.TrimSpace(query.Get("response_type")),
			"client_id":             strings.TrimSpace(query.Get("client_id")),
			"has_redirect_uri":      strings.TrimSpace(query.Get("redirect_uri")) != "",
			"has_resource":          strings.TrimSpace(query.Get("resource")) != "",
			"scope":                 normalizeOAuthScope(query.Get("scope")),
			"code_challenge_method": strings.TrimSpace(query.Get("code_challenge_method")),
			"has_code_challenge":    strings.TrimSpace(query.Get("code_challenge")) != "",
			"user_agent":            strings.TrimSpace(r.Header.Get("User-Agent")),
		}
		if query.Get("response_type") != "code" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "unsupported_response_type")
			writeOAuthRedirectOrError(w, r, query.Get("redirect_uri"), query.Get("state"), "unsupported_response_type", "response_type must be code")
			return
		}

		redirectURI := strings.TrimSpace(query.Get("redirect_uri"))
		clientID := strings.TrimSpace(query.Get("client_id"))
		codeChallenge := strings.TrimSpace(query.Get("code_challenge"))
		codeChallengeMethod := strings.TrimSpace(query.Get("code_challenge_method"))
		resource := strings.TrimSpace(query.Get("resource"))
		scope := normalizeOAuthScope(query.Get("scope"))
		if scope == "" {
			scope = "mcp:connect"
		}
		if redirectURI == "" || clientID == "" || codeChallenge == "" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "missing_redirect_client_or_challenge")
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "invalid_request", "redirect_uri, client_id and code_challenge are required")
			return
		}
		if codeChallengeMethod != "S256" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "invalid_code_challenge_method")
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "invalid_request", "code_challenge_method must be S256")
			return
		}

		projectToken := projectTokenFromOAuthResource(resource)
		if projectToken == "" {
			projectToken = strings.TrimSpace(query.Get("project_token"))
		}
		lookupName := clientID
		var claudeID uint
		if strings.HasPrefix(clientID, models.ClaudeClientPrefix) && redirectURI != models.ClaudeCallback && projectToken == "" {
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_request", "invalid OAuth callback")
			return
		}
		if redirectURI == models.ClaudeCallback && strings.HasPrefix(clientID, models.ClaudeClientPrefix) {
			authorizeDetail["provider"] = "claude"
			binding, err := claudeBinding(r.Context(), runtime, clientID)
			if err != nil {
				logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "client_lookup_failed")
				writeOAuthTokenError(w, http.StatusInternalServerError, "server_error", "OAuth lookup failed")
				return
			}
			if binding == nil || !matchesClaudeProject(query, binding.ProjectToken) {
				logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "invalid_client_or_project")
				writeOAuthTokenError(w, http.StatusBadRequest, "invalid_request", "OAuth client or project mismatch")
				return
			}
			projectToken, lookupName, claudeID = binding.ProjectToken, binding.Name, binding.ID
		}
		project, err := loadProjectOAuthRecord(r.Context(), runtime, projectToken)
		if err != nil {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "project_lookup_failed:"+err.Error())
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "server_error", err.Error())
			return
		}
		if project == nil {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_authorize_failed", authorizeDetail, "project_not_found")
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "invalid_request", "project token was not found in resource")
			return
		}
		authorizeDetail["project_id"] = project.ID
		authorizeDetail["project_name"] = project.Name
		if !project.BearerAuthEnabled || strings.TrimSpace(project.BearerToken) == "" {
			logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "bearer_protection_disabled")
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "access_denied", "project bearer protection must be enabled before OAuth can issue a token")
			return
		}
		oauthClient, oauthClientCount, err := loadProjectOAuthClientByName(r.Context(), runtime, project.ID, lookupName, redirectURI, project.OAuthRedirectURI)
		if err != nil {
			logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "oauth_client_lookup_failed:"+err.Error())
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "server_error", "OAuth client lookup failed")
			return
		}
		if claudeID != 0 && (oauthClient == nil || oauthClient.ID != claudeID || oauthClient.RedirectURI != models.ClaudeCallback) {
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_client", "OAuth connection changed")
			return
		}
		projectOAuthClientID := uint(0)
		configuredRedirectURI := project.OAuthRedirectURI
		if oauthClient != nil {
			if !oauthClient.IsEnabled {
				logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "oauth_client_disabled")
				writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "access_denied", "OAuth client is disabled")
				return
			}
			projectOAuthClientID = oauthClient.ID
			authorizeDetail["oauth_client_name"] = oauthClient.Name
			configuredRedirectURI = oauthClient.RedirectURI
		} else if strings.HasPrefix(clientID, models.ClaudeClientPrefix) {
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_client", "unknown OAuth connection")
			return
		} else if oauthClientCount > 0 {
			legacyRedirectURI := strings.TrimSpace(project.OAuthRedirectURI)
			if legacyRedirectURI == "" || (!models.IsChatGPTCallback(legacyRedirectURI) && redirectURI != legacyRedirectURI) {
				logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "oauth_client_not_found")
				writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "invalid_request", "OAuth client was not found")
				return
			}
		}
		if !oauthRedirectURIAllowed(redirectURI, configuredRedirectURI) && !storage.ChatGPTCallbackAllowed(runtime.DB.WithContext(r.Context()), project.ID, projectOAuthClientID, configuredRedirectURI, redirectURI) {
			if models.IsChatGPTCallback(configuredRedirectURI) {
				authorizeDetail["provider"] = "chatgpt"
				if models.ReviewableChatGPTCallback(redirectURI) {
					ref, refErr := randomURLToken(18)
					if refErr == nil && storage.ProposeChatGPTCallback(runtime.DB.WithContext(r.Context()), models.ChatGPTCallbackReview{ProjectID: project.ID, ClientID: projectOAuthClientID, Original: configuredRedirectURI, Candidate: redirectURI, Reference: ref}) == nil {
						authorizeDetail["callback_review"] = ref
					}
				}
				logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "redirect_uri_mismatch")
				writeOAuthTokenError(w, http.StatusBadRequest, "invalid_request", "ChatGPT callback mismatch. Check the project logs in MCPBox.")
				return
			}
			logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "redirect_uri_mismatch")
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "invalid_request", "redirect_uri does not match the callback URL configured in the project")
			return
		}

		code, err := randomURLToken(32)
		if err != nil {
			logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_failed", authorizeDetail, "code_generation_failed:"+err.Error())
			writeOAuthRedirectOrError(w, r, redirectURI, query.Get("state"), "server_error", err.Error())
			return
		}
		chatGPTOAuthCodes.Lock()
		chatGPTOAuthCodes.items[code] = chatGPTOAuthCode{
			Code:                 code,
			ProjectToken:         project.Token,
			ProjectOAuthClientID: projectOAuthClientID,
			ClientID:             clientID,
			RedirectURI:          redirectURI,
			Resource:             resource,
			Scope:                scope,
			CodeChallenge:        codeChallenge,
			CodeChallengeMethod:  codeChallengeMethod,
			ExpiresAt:            time.Now().Add(chatGPTOAuthCodeTTL),
		}
		chatGPTOAuthCodes.Unlock()
		authorizeDetail["issued_code"] = true
		authorizeDetail["expires_at"] = time.Now().Add(chatGPTOAuthCodeTTL).UTC().Format(time.RFC3339)
		logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_authorize_succeeded", authorizeDetail, "")

		target, err := url.Parse(redirectURI)
		if err != nil {
			proauth.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid redirect_uri"})
			return
		}
		values := target.Query()
		values.Set("code", code)
		if state := strings.TrimSpace(query.Get("state")); state != "" {
			values.Set("state", state)
		}
		values.Set("iss", requestOrigin(r))
		target.RawQuery = values.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
	})

	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", map[string]any{
				"stage":      "token",
				"user_agent": strings.TrimSpace(r.Header.Get("User-Agent")),
			}, "parse_form_failed:"+err.Error())
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		tokenDetail := map[string]any{
			"stage":             "token",
			"grant_type":        strings.TrimSpace(r.PostForm.Get("grant_type")),
			"client_id":         strings.TrimSpace(r.PostForm.Get("client_id")),
			"has_redirect_uri":  strings.TrimSpace(r.PostForm.Get("redirect_uri")) != "",
			"has_code":          strings.TrimSpace(r.PostForm.Get("code")) != "",
			"has_code_verifier": strings.TrimSpace(r.PostForm.Get("code_verifier")) != "",
			"auth_method":       oauthTokenAuthMethod(r),
			"has_client_secret": clientSecretFromOAuthTokenRequest(r) != "",
			"user_agent":        strings.TrimSpace(r.Header.Get("User-Agent")),
			"basic_auth_client": clientIDFromBasicAuth(r),
			"content_type":      strings.TrimSpace(r.Header.Get("Content-Type")),
		}
		if r.PostForm.Get("grant_type") != "authorization_code" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "unsupported_grant_type")
			writeOAuthTokenError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code")
			return
		}

		code := strings.TrimSpace(r.PostForm.Get("code"))
		codeVerifier := strings.TrimSpace(r.PostForm.Get("code_verifier"))
		redirectURI := strings.TrimSpace(r.PostForm.Get("redirect_uri"))
		clientID := strings.TrimSpace(r.PostForm.Get("client_id"))
		clientSecret := clientSecretFromOAuthTokenRequest(r)
		if code == "" || codeVerifier == "" || redirectURI == "" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "missing_code_verifier_or_redirect")
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_request", "code, redirect_uri and code_verifier are required")
			return
		}

		chatGPTOAuthCodes.Lock()
		record, ok := chatGPTOAuthCodes.items[code]
		chatGPTOAuthCodes.Unlock()
		if !ok || time.Now().After(record.ExpiresAt) {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "authorization_code_invalid_or_expired")
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid or expired")
			return
		}
		tokenDetail["stored_client_id"] = record.ClientID
		tokenDetail["has_resource"] = record.Resource != ""
		if record.RedirectURI == models.ClaudeCallback {
			tokenDetail["provider"] = "claude"
			if !matchesClaudeProject(r.PostForm, record.ProjectToken) {
				logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "project_mismatch")
				writeOAuthTokenError(w, http.StatusBadRequest, "invalid_target", "project mismatch")
				return
			}
		}
		tokenDetail["scope"] = record.Scope
		if clientID == "" {
			clientID = clientIDFromBasicAuth(r)
			tokenDetail["client_id"] = clientID
		}
		if clientID != record.ClientID || redirectURI != record.RedirectURI {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "client_id_or_redirect_mismatch")
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_grant", "client_id or redirect_uri does not match the authorization request")
			return
		}
		if !verifyPKCES256(record.CodeChallenge, codeVerifier) {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "pkce_verification_failed")
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match code_challenge")
			return
		}

		project, err := loadProjectOAuthRecord(r.Context(), runtime, record.ProjectToken)
		if err != nil {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "project_lookup_failed:"+err.Error())
			writeOAuthTokenError(w, http.StatusInternalServerError, "server_error", err.Error())
			return
		}
		if project == nil || !project.BearerAuthEnabled || strings.TrimSpace(project.BearerToken) == "" {
			logOAuthAudit(runtime, r.Context(), nil, "project_oauth_token_failed", tokenDetail, "project_bearer_protection_unavailable")
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_grant", "project bearer protection is not available")
			return
		}
		tokenDetail["project_id"] = project.ID
		tokenDetail["project_name"] = project.Name
		expectedSecret := project.BearerToken
		accessToken := project.BearerToken
		if record.ProjectOAuthClientID != 0 {
			oauthClient, clientErr := loadProjectOAuthClientByID(r.Context(), runtime, record.ProjectOAuthClientID)
			if clientErr != nil {
				logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_token_failed", tokenDetail, "oauth_client_lookup_failed:"+clientErr.Error())
				writeOAuthTokenError(w, http.StatusInternalServerError, "server_error", "OAuth client lookup failed")
				return
			}
			if oauthClient == nil || !oauthClient.IsEnabled || oauthClient.ProjectID != project.ID || !oauthClient.matchesID(clientID) || !storage.ChatGPTCallbackAllowed(runtime.DB.WithContext(r.Context()), project.ID, oauthClient.ID, oauthClient.RedirectURI, redirectURI) {
				logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_token_failed", tokenDetail, "oauth_client_invalid_or_disabled")
				writeOAuthTokenError(w, http.StatusUnauthorized, "invalid_client", "OAuth client is invalid or disabled")
				return
			}
			expectedSecret = oauthClient.Token
			accessToken = oauthClient.Token
			tokenDetail["oauth_client_name"] = oauthClient.Name
		}
		if !constantTimeEqual(clientSecret, expectedSecret) {
			logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_token_failed", tokenDetail, "client_secret_mismatch")
			writeOAuthTokenError(w, http.StatusUnauthorized, "invalid_client", "invalid OAuth client secret")
			return
		}

		chatGPTOAuthCodes.Lock()
		if _, exists := chatGPTOAuthCodes.items[code]; !exists {
			chatGPTOAuthCodes.Unlock()
			writeOAuthTokenError(w, http.StatusBadRequest, "invalid_grant", "authorization code already used")
			return
		}
		delete(chatGPTOAuthCodes.items, code)
		chatGPTOAuthCodes.Unlock()
		logOAuthAudit(runtime, r.Context(), &project.ID, "project_oauth_token_succeeded", tokenDetail, "")

		proauth.WriteJSON(w, http.StatusOK, map[string]any{
			"access_token": accessToken,
			"token_type":   "Bearer",
			"scope":        record.Scope,
		})
	})
}

type claudeProjectBinding struct {
	ID           uint
	Name         string
	ProjectToken string
}

// Resolve only explicitly registered Claude credentials. Never guess a project
// by its display name, the request User-Agent or the number of projects.
func claudeBinding(ctx context.Context, runtime *app.RuntimeContext, clientID string) (*claudeProjectBinding, error) {
	id, err := strconv.ParseUint(strings.TrimPrefix(clientID, models.ClaudeClientPrefix), 10, 63)
	if err != nil || id == 0 || models.ClaudeClientID(uint(id)) != clientID {
		return nil, nil
	}
	var row claudeProjectBinding
	result := runtime.DB.WithContext(ctx).Table("project_oauth_clients AS c").
		Select("c.id, c.name, p.token AS project_token").
		Joins("JOIN projects AS p ON p.id = c.project_id").
		Where("c.id = ? AND c.redirect_uri = ? AND c.is_enabled = ?", id, models.ClaudeCallback, true).
		Take(&row)
	if errors.Is(result.Error, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, result.Error
}

func matchesClaudeProject(values url.Values, token string) bool {
	for _, v := range values["resource"] {
		parsed, err := url.Parse(v)
		if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || (parsed.Path != "/mcp/"+token && parsed.Path != "/connect/"+token) {
			return false
		}
	}
	for _, v := range values["project_token"] {
		if v != token {
			return false
		}
	}
	return true
}

func (c *projectOAuthClientRecord) matchesID(id string) bool {
	if c.RedirectURI == models.ClaudeCallback && strings.HasPrefix(id, models.ClaudeClientPrefix) {
		return id == models.ClaudeClientID(c.ID)
	}
	return c.Name == id
}

func loadProjectOAuthRecord(ctx context.Context, runtime *app.RuntimeContext, token string) (*projectOAuthRecord, error) {
	token = strings.TrimSpace(token)
	if runtime == nil || runtime.DB == nil {
		return nil, errors.New("runtime database is not configured")
	}
	if token == "" {
		return nil, nil
	}

	var row struct {
		ID                uint
		Name              string
		Token             string
		BearerAuthEnabled bool
		BearerToken       string
		OAuthRedirectURI  string `gorm:"column:oauth_redirect_uri"`
	}
	err := runtime.DB.WithContext(ctx).
		Table("projects").
		Select("id, name, token, bearer_auth_enabled, bearer_token, oauth_redirect_uri").
		Where("token = ?", token).
		First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &projectOAuthRecord{
		ID:                row.ID,
		Name:              row.Name,
		Token:             row.Token,
		BearerAuthEnabled: row.BearerAuthEnabled,
		BearerToken:       row.BearerToken,
		OAuthRedirectURI:  row.OAuthRedirectURI,
	}, nil
}

func loadProjectOAuthClientByName(ctx context.Context, runtime *app.RuntimeContext, projectID uint, name, callback, legacy string) (*projectOAuthClientRecord, int64, error) {
	if runtime == nil || runtime.DB == nil {
		return nil, 0, errors.New("runtime database is not configured")
	}
	var count int64
	// Adding a Claude connection must not shadow a legacy ChatGPT client.
	query := runtime.DB.WithContext(ctx).Table("project_oauth_clients").Where("project_id = ?", projectID)
	if callback != models.ClaudeCallback && (callback == legacy || strings.HasPrefix(callback, "https://chatgpt.com/") || strings.HasPrefix(callback, "https://chat.openai.com/")) {
		query = query.Where("redirect_uri <> ?", models.ClaudeCallback)
	}
	query = query.Session(&gorm.Session{})
	if err := query.Count(&count).Error; err != nil {
		return nil, 0, err
	}
	if count == 0 {
		return nil, 0, nil
	}
	var row projectOAuthClientRecord
	err := query.Select("id, project_id, name, redirect_uri, token, is_enabled").
		Where("name = ?", strings.TrimSpace(name)).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, count, nil
	}
	if err != nil {
		return nil, count, err
	}
	return &row, count, nil
}

func loadProjectOAuthClientByID(ctx context.Context, runtime *app.RuntimeContext, clientID uint) (*projectOAuthClientRecord, error) {
	if runtime == nil || runtime.DB == nil {
		return nil, errors.New("runtime database is not configured")
	}
	var row projectOAuthClientRecord
	err := runtime.DB.WithContext(ctx).
		Table("project_oauth_clients").
		Select("id, project_id, name, redirect_uri, token, is_enabled").
		Where("id = ?", clientID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func oauthRedirectURIAllowed(redirectURI, configured string) bool {
	redirectURI = strings.TrimSpace(redirectURI)
	configured = strings.TrimSpace(configured)
	if redirectURI == "" {
		return false
	}
	if configured == "" {
		return true
	}
	return redirectURI == configured
}

func logOAuthAudit(runtime *app.RuntimeContext, ctx context.Context, projectID *uint, action string, detail map[string]any, outcome string) {
	if runtime == nil || runtime.LogAudit == nil {
		return
	}
	payload := make(map[string]any, len(detail)+1)
	for key, value := range detail {
		payload[key] = value
	}
	if strings.TrimSpace(outcome) != "" {
		payload["outcome"] = strings.TrimSpace(outcome)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(fmt.Sprintf(`{"outcome":%q}`, strings.TrimSpace(outcome)))
	}
	actor := "chatgpt_oauth"
	if detail["provider"] == "claude" {
		actor = "claude_oauth"
	}
	if name, ok := detail["oauth_client_name"].(string); ok && action == "project_oauth_token_succeeded" {
		actor = name
	}
	_ = runtime.LogAudit(ctx, app.AuditEntry{
		ProjectID: projectID,
		Action:    action,
		Actor:     actor,
		Detail:    string(raw),
	})
}

func projectTokenFromOAuthResource(resource string) string {
	resource = strings.TrimSpace(resource)
	if resource == "" {
		return ""
	}
	parsed, err := url.Parse(resource)
	if err != nil {
		return ""
	}
	cleanedPath := strings.Trim(parsed.EscapedPath(), "/")
	parts := strings.Split(cleanedPath, "/")
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "mcp" || parts[i] == "connect" {
			if token, err := url.PathUnescape(parts[i+1]); err == nil {
				return strings.TrimSpace(token)
			}
			return strings.TrimSpace(parts[i+1])
		}
	}
	return ""
}

func requestOrigin(r *http.Request) string {
	if configured := strings.TrimRight(strings.TrimSpace(os.Getenv("MCPBOX_PUBLIC_MCP_URL")), "/"); configured != "" {
		if parsed, err := url.Parse(configured); err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "" && (parsed.Path == "" || parsed.Path == "/") {
			return parsed.Scheme + "://" + parsed.Host
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwardedProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwardedProto != "" {
		scheme = forwardedProto
	}
	host := strings.TrimSpace(r.Host)
	if forwardedHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); forwardedHost != "" {
		host = forwardedHost
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

func writeOAuthRedirectOrError(w http.ResponseWriter, r *http.Request, redirectURI, state, code, description string) {
	redirectURI = strings.TrimSpace(redirectURI)
	if redirectURI == "" {
		proauth.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
		return
	}
	target, err := url.Parse(redirectURI)
	if err != nil {
		proauth.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
		return
	}
	values := target.Query()
	values.Set("error", code)
	if description != "" {
		values.Set("error_description", description)
	}
	if strings.TrimSpace(state) != "" {
		values.Set("state", state)
	}
	target.RawQuery = values.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func writeOAuthTokenError(w http.ResponseWriter, status int, code, description string) {
	proauth.WriteJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func clientSecretFromOAuthTokenRequest(r *http.Request) string {
	if _, password, ok := r.BasicAuth(); ok {
		return strings.TrimSpace(password)
	}
	return strings.TrimSpace(r.PostForm.Get("client_secret"))
}

func clientIDFromBasicAuth(r *http.Request) string {
	username, _, ok := r.BasicAuth()
	if !ok {
		return ""
	}
	return strings.TrimSpace(username)
}

func oauthTokenAuthMethod(r *http.Request) string {
	if _, _, ok := r.BasicAuth(); ok {
		return "client_secret_basic"
	}
	if strings.TrimSpace(r.PostForm.Get("client_secret")) != "" {
		return "client_secret_post"
	}
	return "none"
}

func verifyPKCES256(expectedChallenge, verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	actual := base64.RawURLEncoding.EncodeToString(sum[:])
	return constantTimeEqual(actual, expectedChallenge)
}

func constantTimeEqual(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func randomURLToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func normalizeOAuthScope(scope string) string {
	fields := strings.Fields(scope)
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}
