package storage

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ArturSaleev/MCPBox/internal/models"
	"github.com/ArturSaleev/MCPBox/internal/skills"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Store struct {
	db       *gorm.DB
	dataRoot string
}

func (s *Store) DB() *gorm.DB {
	if s == nil {
		return nil
	}
	return s.db
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *Store) DataRoot() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.dataRoot)
}

func NewStore(dsn string) (*Store, error) {
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}

	if err := migrateLegacyProjectOAuthClientTable(db); err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&models.CLICatalogDismissal{}, &models.CLI{}, &models.ProjectCLI{}, &models.Project{}, &models.MCPServer{}); err != nil {
		return nil, err
	}
	if err := ensureProjectOAuthClientSchema(db); err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&models.AuditLog{}, &models.ChatGPTCallbackReview{}); err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&models.PerformanceMetric{}); err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(
		&skills.CatalogCache{}, &skills.Skill{}, &skills.Binding{}, &skills.Job{},
		&models.ProjectCatalogSettings{},
		&models.IntegrationCatalogItem{},
		&models.InstalledIntegration{},
		&models.InstalledPackage{},
		&models.ProjectPackageInstance{},
	); err != nil {
		return nil, err
	}
	if err := migrateLegacyProjectSchema(db); err != nil {
		return nil, err
	}
	if err := migrateLegacyMCPServerSchema(db); err != nil {
		return nil, err
	}
	if err := migrateLegacyRAGCollectionSchema(db); err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&models.RAGCollection{}, &models.ProjectRAGCollection{}); err != nil {
		return nil, err
	}

	return &Store{
		db:       db,
		dataRoot: resolveDataRoot(dsn),
	}, nil
}

func ensureProjectOAuthClientSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable(&models.ProjectOAuthClient{}) {
		return db.AutoMigrate(&models.ProjectOAuthClient{})
	}

	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS idx_project_oauth_clients_project_id ON project_oauth_clients(project_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_project_oauth_clients_token ON project_oauth_clients(token)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_project_oauth_client_name ON project_oauth_clients(project_id, name)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			return err
		}
	}
	return nil
}

func migrateLegacyProjectOAuthClientTable(db *gorm.DB) error {
	const (
		legacyTable    = "project_o_auth_clients"
		canonicalTable = "project_oauth_clients"
	)

	if !db.Migrator().HasTable(legacyTable) {
		return nil
	}

	canonicalExists := db.Migrator().HasTable(canonicalTable)
	return db.Transaction(func(tx *gorm.DB) error {
		if !canonicalExists {
			if err := tx.Exec(`
				CREATE TABLE project_oauth_clients (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					project_id INTEGER NOT NULL,
					name TEXT NOT NULL,
					redirect_uri TEXT NOT NULL,
					token TEXT NOT NULL,
					is_enabled NUMERIC NOT NULL DEFAULT true,
					created_at DATETIME,
					updated_at DATETIME
				)
			`).Error; err != nil {
				return err
			}
			if err := tx.Exec(`
				INSERT INTO project_oauth_clients
					(id, project_id, name, redirect_uri, token, is_enabled, created_at, updated_at)
				SELECT id, project_id, name, redirect_uri, token, is_enabled, created_at, updated_at
				FROM project_o_auth_clients
			`).Error; err != nil {
				return err
			}
		} else if err := tx.Exec(`
			INSERT OR IGNORE INTO project_oauth_clients
				(project_id, name, redirect_uri, token, is_enabled, created_at, updated_at)
			SELECT project_id, name, redirect_uri, token, is_enabled, created_at, updated_at
			FROM project_o_auth_clients
		`).Error; err != nil {
			return err
		}

		if err := tx.Exec(`DROP TABLE project_o_auth_clients`).Error; err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE INDEX IF NOT EXISTS idx_project_oauth_clients_project_id ON project_oauth_clients(project_id)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_project_oauth_clients_token ON project_oauth_clients(token)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_project_oauth_client_name ON project_oauth_clients(project_id, name)`,
		} {
			if err := tx.Exec(statement).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func resolveDataRoot(dsn string) string {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "."
		}
		return cwd
	}
	if strings.HasPrefix(trimmed, ":") || strings.HasPrefix(trimmed, "file:") {
		cwd, err := os.Getwd()
		if err != nil {
			return "."
		}
		return cwd
	}

	absolute, err := filepath.Abs(trimmed)
	if err != nil {
		cwd, cwdErr := os.Getwd()
		if cwdErr != nil {
			return "."
		}
		return cwd
	}
	return filepath.Dir(absolute)
}

func migrateLegacyProjectSchema(db *gorm.DB) error {
	if db.Migrator().HasTable(&models.Project{}) && !db.Migrator().HasColumn(&models.Project{}, "oauth_redirect_uri") {
		if err := db.Exec(`ALTER TABLE projects ADD COLUMN oauth_redirect_uri TEXT`).Error; err != nil {
			return err
		}
	}
	if db.Migrator().HasTable(&models.Project{}) && !db.Migrator().HasColumn(&models.Project{}, "prompt_profiles_json") {
		if err := db.Exec(`ALTER TABLE projects ADD COLUMN prompt_profiles_json TEXT`).Error; err != nil {
			return err
		}
	}

	if !db.Migrator().HasColumn(&models.Project{}, "primary_server_id") {
		return nil
	}

	if err := db.Exec(`DROP INDEX IF EXISTS idx_projects_primary_server_id`).Error; err != nil {
		return err
	}
	if err := db.Exec(`ALTER TABLE projects DROP COLUMN primary_server_id`).Error; err == nil {
		return nil
	}

	return db.Transaction(func(tx *gorm.DB) error {
		const replacementTable = "projects__mcpbox_rebuild"

		if err := tx.Exec(fmt.Sprintf(`DROP TABLE IF EXISTS %s`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`
			CREATE TABLE %s (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT NOT NULL,
				description TEXT,
				root_path TEXT,
				token TEXT NOT NULL,
				is_paused NUMERIC NOT NULL DEFAULT 0,
				created_at DATETIME,
				updated_at DATETIME
			)
		`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`
			INSERT INTO %s (id, name, description, root_path, token, is_paused, created_at, updated_at)
			SELECT id, name, description, root_path, token, is_paused, created_at, updated_at
			FROM projects
		`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DROP TABLE projects`).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`ALTER TABLE %s RENAME TO projects`, replacementTable)).Error; err != nil {
			return err
		}
		return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_token ON projects(token)`).Error
	})
}

func migrateLegacyRAGCollectionSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable(&models.RAGCollection{}) {
		return nil
	}
	if !db.Migrator().HasColumn("rag_collections", "project_id") {
		return nil
	}

	return db.Transaction(func(tx *gorm.DB) error {
		const replacementTable = "rag_collections__mcpbox_rebuild"

		if err := tx.Exec(`CREATE TABLE IF NOT EXISTS project_rag_collections (
			project_id INTEGER NOT NULL,
			rag_collection_id INTEGER NOT NULL,
			created_at DATETIME,
			PRIMARY KEY (project_id, rag_collection_id)
		)`).Error; err != nil {
			return err
		}
		if !tx.Migrator().HasColumn("project_rag_collections", "created_at") {
			if err := tx.Exec(`ALTER TABLE project_rag_collections ADD COLUMN created_at DATETIME`).Error; err != nil {
				return err
			}
		}

		if err := tx.Exec(fmt.Sprintf(`DROP TABLE IF EXISTS %s`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`
			CREATE TABLE %s (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				collection_id TEXT NOT NULL,
				name TEXT NOT NULL,
				data_type TEXT NOT NULL DEFAULT 'code',
				index_path TEXT NOT NULL,
				created_at DATETIME,
				updated_at DATETIME
			)
		`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`
			INSERT INTO %s (id, collection_id, name, data_type, index_path, created_at, updated_at)
			SELECT
				id,
				collection_id,
				name,
				CASE
					WHEN COALESCE(TRIM(data_type), '') = '' THEN 'code'
					ELSE data_type
				END,
				index_path,
				created_at,
				updated_at
			FROM rag_collections
		`, replacementTable)).Error; err != nil {
			return err
		}
		if err := tx.Exec(`
			INSERT OR IGNORE INTO project_rag_collections (project_id, rag_collection_id, created_at)
			SELECT project_id, id, created_at
			FROM rag_collections
			WHERE project_id IS NOT NULL
		`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DROP TABLE rag_collections`).Error; err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`ALTER TABLE %s RENAME TO rag_collections`, replacementTable)).Error; err != nil {
			return err
		}
		return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_rag_collections_collection_id ON rag_collections(collection_id)`).Error
	})
}

func migrateLegacyMCPServerSchema(db *gorm.DB) error {
	if !db.Migrator().HasTable(&models.MCPServer{}) {
		return nil
	}

	type columnSpec struct {
		name       string
		definition string
	}

	columns := []columnSpec{
		{name: "bearer_token_env_var", definition: "TEXT"},
		{name: "headers_json", definition: "TEXT"},
		{name: "header_env_json", definition: "TEXT"},
		{name: "auth_type", definition: "TEXT NOT NULL DEFAULT 'none'"},
		{name: "oauth_provider", definition: "TEXT"},
		{name: "oauth_authorize_url", definition: "TEXT"},
		{name: "oauth_token_url", definition: "TEXT"},
		{name: "oauth_refresh_url", definition: "TEXT"},
		{name: "oauth_use_pkce", definition: "NUMERIC NOT NULL DEFAULT 1"},
		{name: "oauth_scope_delimiter", definition: "TEXT NOT NULL DEFAULT ' '"},
		{name: "oauth_client_auth_method", definition: "TEXT NOT NULL DEFAULT 'client_secret_basic'"},
		{name: "oauth_authorize_params_json", definition: "TEXT"},
		{name: "oauth_token_params_json", definition: "TEXT"},
		{name: "oauth_client_id", definition: "TEXT"},
		{name: "oauth_client_secret", definition: "TEXT"},
		{name: "oauth_scopes_json", definition: "TEXT"},
		{name: "oauth_access_token", definition: "TEXT"},
		{name: "oauth_refresh_token", definition: "TEXT"},
		{name: "oauth_token_expiry", definition: "DATETIME"},
		{name: "oauth_connected_at", definition: "DATETIME"},
		{name: "oauth_last_error", definition: "TEXT"},
		{name: "disabled_tools_json", definition: "TEXT"},
		{name: "is_enabled", definition: "NUMERIC NOT NULL DEFAULT 1"},
		{name: "health_status", definition: "TEXT NOT NULL DEFAULT 'unknown'"},
		{name: "health_error", definition: "TEXT"},
		{name: "health_checked_at", definition: "DATETIME"},
	}

	for _, column := range columns {
		if db.Migrator().HasColumn(&models.MCPServer{}, column.name) {
			continue
		}
		if err := db.Exec(fmt.Sprintf(
			`ALTER TABLE mcp_servers ADD COLUMN %s %s`,
			column.name,
			column.definition,
		)).Error; err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) CreateProject(ctx context.Context, project *models.Project) error {
	if project.Token == "" {
		token, err := newProjectToken()
		if err != nil {
			return err
		}
		project.Token = token
	}

	if project.BearerAuthEnabled {
		if project.BearerToken == "" {
			token, err := NewProjectBearerToken()
			if err != nil {
				return err
			}
			project.BearerToken = token
		}
	}

	return s.db.WithContext(ctx).Create(project).Error
}

func (s *Store) UpdateProject(ctx context.Context, projectID uint, name, description, rootPath, prompt, promptProfilesJSON string, identityVerification bool, bearerAuthEnabled bool, oauthRedirectURI string) error {
	updates := map[string]any{
		"name":                  name,
		"description":           description,
		"root_path":             rootPath,
		"prompt":                prompt,
		"prompt_profiles_json":  promptProfilesJSON,
		"identity_verification": identityVerification,
		"bearer_auth_enabled":   bearerAuthEnabled,
		"oauth_redirect_uri":    strings.TrimSpace(oauthRedirectURI),
	}

	if bearerAuthEnabled {
		var project models.Project
		if err := s.db.WithContext(ctx).Select("bearer_token").First(&project, projectID).Error; err != nil {
			return err
		}
		if strings.TrimSpace(project.BearerToken) == "" {
			token, err := NewProjectBearerToken()
			if err != nil {
				return err
			}
			updates["bearer_token"] = token
		}
	}

	return s.db.WithContext(ctx).Model(&models.Project{}).
		Where("id = ?", projectID).
		Updates(updates).Error
}

func (s *Store) UpdateProjectLlamaCppSettings(ctx context.Context, projectID uint, modelPath, modelName string) error {
	return s.db.WithContext(ctx).Model(&models.Project{}).
		Where("id = ?", projectID).
		Updates(map[string]any{
			"llama_cpp_model_path": strings.TrimSpace(modelPath),
			"llama_cpp_model_name": strings.TrimSpace(modelName),
		}).Error
}

func (s *Store) DuplicateProject(ctx context.Context, source *models.Project, name string) (*models.Project, error) {
	if source == nil {
		return nil, errors.New("source project is required")
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("name is required")
	}

	token, err := newProjectToken()
	if err != nil {
		return nil, err
	}

	bearerToken := ""
	if source.BearerAuthEnabled {
		bearerToken, err = NewProjectBearerToken()
		if err != nil {
			return nil, err
		}
	}

	var duplicatedProjectID uint
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		duplicated := &models.Project{
			Name:                  name,
			Description:           source.Description,
			RootPath:              source.RootPath,
			CLIWorkdirMode:        source.CLIWorkdirMode,
			CLIAllowedDirectories: append([]string{}, source.CLIAllowedDirectories...),
			Token:                 token,
			IsPaused:              source.IsPaused,
			IdentityVerification:  source.IdentityVerification,
			BearerAuthEnabled:     source.BearerAuthEnabled,
			BearerToken:           bearerToken,
			Prompt:                source.Prompt,
			LlamaCppModelPath:     source.LlamaCppModelPath,
			LlamaCppModelName:     source.LlamaCppModelName,
		}
		if err := tx.Create(duplicated).Error; err != nil {
			return err
		}
		duplicatedProjectID = duplicated.ID

		serverIDs := make(map[uint]uint, len(source.Servers))
		for _, existing := range source.Servers {
			cloned := existing
			cloned.ID = 0
			cloned.ProjectID = duplicated.ID
			cloned.HealthStatus = models.ServerHealthUnknown
			cloned.HealthError = ""
			cloned.HealthCheckedAt = nil
			cloned.CreatedAt = time.Time{}
			cloned.UpdatedAt = time.Time{}
			if err := tx.Create(&cloned).Error; err != nil {
				return err
			}
			serverIDs[existing.ID] = cloned.ID
		}

		for _, integration := range source.InstalledIntegrations {
			cloned := integration
			cloned.ID = 0
			cloned.ProjectID = duplicated.ID
			cloned.CreatedAt = time.Time{}
			cloned.UpdatedAt = time.Time{}
			if integration.ServerID != nil {
				if nextServerID, ok := serverIDs[*integration.ServerID]; ok {
					cloned.ServerID = &nextServerID
				} else {
					cloned.ServerID = nil
				}
			}
			if err := tx.Create(&cloned).Error; err != nil {
				return err
			}
		}

		for _, instance := range source.PackageInstances {
			cloned := instance
			cloned.ID = 0
			cloned.ProjectID = duplicated.ID
			cloned.CreatedAt = time.Time{}
			cloned.UpdatedAt = time.Time{}
			if instance.ServerID != nil {
				if nextServerID, ok := serverIDs[*instance.ServerID]; ok {
					cloned.ServerID = &nextServerID
				} else {
					cloned.ServerID = nil
				}
			}
			if err := tx.Create(&cloned).Error; err != nil {
				return err
			}
		}

		var skillBindings []skills.Binding
		if err := tx.Where("project_id = ?", source.ID).Find(&skillBindings).Error; err != nil {
			return err
		}
		for _, binding := range skillBindings {
			binding.ProjectID = duplicated.ID
			binding.CreatedAt = time.Time{}
			if err := tx.Create(&binding).Error; err != nil {
				return err
			}
		}
		for _, entry := range source.CLIs {
			if err := tx.Create(&models.ProjectCLI{ProjectID: duplicated.ID, CLIID: entry.ID}).Error; err != nil {
				return err
			}
		}

		for _, collection := range source.RAGCollections {
			link := &models.ProjectRAGCollection{
				ProjectID:       duplicated.ID,
				RAGCollectionID: collection.ID,
			}
			if err := tx.Where(link).FirstOrCreate(link).Error; err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return s.GetProject(ctx, duplicatedProjectID)
}

func (s *Store) ListProjects(ctx context.Context) ([]models.Project, error) {
	var projects []models.Project
	err := s.db.WithContext(ctx).
		Preload("CLIs").
		Preload("Servers").
		Preload("RAGCollections").
		Preload("InstalledIntegrations").
		Preload("PackageInstances").
		Preload("PackageInstances.InstalledPackage").
		Order("id asc").
		Find(&projects).Error
	return projects, err
}

func (s *Store) GetProject(ctx context.Context, id uint) (*models.Project, error) {
	var project models.Project
	err := s.db.WithContext(ctx).
		Preload("CLIs").
		Preload("Servers").
		Preload("RAGCollections").
		Preload("InstalledIntegrations").
		Preload("PackageInstances").
		Preload("PackageInstances.InstalledPackage").
		First(&project, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	return &project, err
}

func (s *Store) GetProjectByToken(ctx context.Context, token string) (*models.Project, error) {
	var project models.Project
	err := s.db.WithContext(ctx).
		Preload("CLIs").
		Preload("Servers").
		Preload("RAGCollections").
		Preload("InstalledIntegrations").
		Preload("PackageInstances").
		Preload("PackageInstances.InstalledPackage").
		Where("token = ?", token).
		First(&project).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	return &project, err
}

func (s *Store) ListProjectOAuthClients(ctx context.Context, projectID uint) ([]models.ProjectOAuthClient, error) {
	var clients []models.ProjectOAuthClient
	err := s.db.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("id asc").
		Find(&clients).Error
	return clients, err
}

func (s *Store) CreateProjectOAuthClient(ctx context.Context, client *models.ProjectOAuthClient) error {
	if client == nil {
		return errors.New("oauth client is required")
	}
	if strings.TrimSpace(client.Token) == "" {
		token, err := NewProjectOAuthClientToken()
		if err != nil {
			return err
		}
		client.Token = token
	}
	client.Name = strings.TrimSpace(client.Name)
	client.RedirectURI = strings.TrimSpace(client.RedirectURI)
	client.IsEnabled = true
	return s.db.WithContext(ctx).Create(client).Error
}

func (s *Store) GetProjectOAuthClient(ctx context.Context, projectID, clientID uint) (*models.ProjectOAuthClient, error) {
	var client models.ProjectOAuthClient
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND id = ?", projectID, clientID).
		First(&client).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &client, err
}

func (s *Store) GetProjectOAuthClientByName(ctx context.Context, projectID uint, name string) (*models.ProjectOAuthClient, error) {
	var client models.ProjectOAuthClient
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, strings.TrimSpace(name)).
		First(&client).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &client, err
}

func (s *Store) GetProjectOAuthClientByToken(ctx context.Context, projectID uint, token string) (*models.ProjectOAuthClient, error) {
	var client models.ProjectOAuthClient
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND token = ? AND is_enabled = ?", projectID, strings.TrimSpace(token), true).
		First(&client).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &client, err
}

func (s *Store) SetProjectOAuthClientEnabled(ctx context.Context, projectID, clientID uint, enabled bool) error {
	result := s.db.WithContext(ctx).Model(&models.ProjectOAuthClient{}).
		Where("project_id = ? AND id = ?", projectID, clientID).
		Update("is_enabled", enabled)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (s *Store) DeleteProjectOAuthClient(ctx context.Context, projectID, clientID uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("project_id=? AND client_id=?", projectID, clientID).Delete(&models.ChatGPTCallbackReview{}).Error; err != nil {
			return err
		}
		result := tx.
			Where("project_id = ? AND id = ?", projectID, clientID).
			Delete(&models.ProjectOAuthClient{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

func (s *Store) AddServer(ctx context.Context, server *models.MCPServer) error {
	return s.db.WithContext(ctx).Create(server).Error
}

func (s *Store) UpdateServer(ctx context.Context, server *models.MCPServer) error {
	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", server.ID).
		Updates(map[string]any{
			"name":                        server.Name,
			"transport":                   server.Transport,
			"launch_command":              server.LaunchCommand,
			"command":                     server.Command,
			"args_json":                   server.ArgsJSON,
			"env_json":                    server.EnvJSON,
			"env_passthrough_json":        server.EnvPassthroughJSON,
			"working_dir":                 server.WorkingDir,
			"url":                         server.URL,
			"bearer_token_env_var":        server.BearerTokenEnvVar,
			"headers_json":                server.HeadersJSON,
			"header_env_json":             server.HeaderEnvJSON,
			"auth_type":                   server.AuthType,
			"oauth_provider":              server.OAuthProvider,
			"oauth_authorize_url":         server.OAuthAuthorizeURL,
			"oauth_token_url":             server.OAuthTokenURL,
			"oauth_refresh_url":           server.OAuthRefreshURL,
			"oauth_use_pkce":              server.OAuthUsePKCE,
			"oauth_scope_delimiter":       server.OAuthScopeDelimiter,
			"oauth_client_auth_method":    server.OAuthClientAuthMethod,
			"oauth_authorize_params_json": server.OAuthAuthorizeParamsJSON,
			"oauth_token_params_json":     server.OAuthTokenParamsJSON,
			"oauth_client_id":             server.OAuthClientID,
			"oauth_client_secret":         server.OAuthClientSecret,
			"oauth_scopes_json":           server.OAuthScopesJSON,
			"disabled_tools_json":         server.DisabledToolsJSON,
			"auto_start":                  server.AutoStart,
		}).Error
}

func (s *Store) GetServer(ctx context.Context, id uint) (*models.MCPServer, error) {
	var server models.MCPServer
	err := s.db.WithContext(ctx).First(&server, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	return &server, err
}

func (s *Store) ListAutoStartServers(ctx context.Context) ([]models.MCPServer, error) {
	var servers []models.MCPServer
	err := s.db.WithContext(ctx).
		Joins("JOIN projects ON projects.id = mcp_servers.project_id").
		Where("auto_start = ?", true).
		Where("mcp_servers.is_enabled = ?", true).
		Where("projects.is_paused = ?", false).
		Order("mcp_servers.id asc").
		Find(&servers).Error
	return servers, err
}

func (s *Store) DeleteProject(ctx context.Context, projectID uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var running int64
		if err := tx.Model(&skills.Job{}).Where("project_id = ? AND status = ?", projectID, "running").Count(&running).Error; err != nil {
			return err
		}
		if running > 0 {
			return errors.New("project has a running Skill job")
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&skills.Binding{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&skills.Job{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.ProjectCLI{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.AuditLog{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.PerformanceMetric{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.InstalledIntegration{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.ProjectRAGCollection{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.ProjectPackageInstance{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.ChatGPTCallbackReview{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.ProjectOAuthClient{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", projectID).Delete(&models.MCPServer{}).Error; err != nil {
			return err
		}
		return tx.Delete(&models.Project{}, projectID).Error
	})
}

func (s *Store) DeleteServer(ctx context.Context, serverID uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var server models.MCPServer
		if err := tx.First(&server, serverID).Error; err != nil {
			return err
		}

		if err := tx.Where("server_id = ?", serverID).Delete(&models.InstalledIntegration{}).Error; err != nil {
			return err
		}
		if err := tx.Where("server_id = ?", serverID).Delete(&models.ProjectPackageInstance{}).Error; err != nil {
			return err
		}
		if err := tx.Where("server_id = ?", serverID).Delete(&models.AuditLog{}).Error; err != nil {
			return err
		}
		if err := tx.Where("server_id = ?", serverID).Delete(&models.PerformanceMetric{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.MCPServer{}, serverID).Error; err != nil {
			return err
		}

		return nil
	})
}

func newProjectToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return hex.EncodeToString(raw), nil
}

func NewProjectBearerToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	encoded := base64.RawURLEncoding.EncodeToString(raw)
	return "mcpbox_" + encoded, nil
}

func NewProjectOAuthClientToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return "mcpbox_client_" + base64.RawURLEncoding.EncodeToString(raw), nil
}

func (s *Store) RegenerateProjectBearerToken(ctx context.Context, projectID uint) (string, error) {
	var project models.Project
	err := s.db.WithContext(ctx).First(&project, projectID).Error
	if err != nil {
		return "", err
	}

	newToken, err := NewProjectBearerToken()
	if err != nil {
		return "", err
	}

	err = s.db.WithContext(ctx).Model(&models.Project{}).
		Where("id = ?", projectID).
		Update("bearer_token", newToken).Error
	if err != nil {
		return "", err
	}

	return newToken, nil
}

func (s *Store) SetProjectPaused(ctx context.Context, projectID uint, paused bool) error {
	return s.db.WithContext(ctx).Model(&models.Project{}).
		Where("id = ?", projectID).
		Update("is_paused", paused).Error
}

func (s *Store) SetServerEnabled(ctx context.Context, serverID uint, enabled bool) error {
	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", serverID).
		Update("is_enabled", enabled).Error
}

func (s *Store) SetServerDisabledTools(ctx context.Context, serverID uint, disabledToolsJSON string) error {
	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", serverID).
		Update("disabled_tools_json", disabledToolsJSON).Error
}

func (s *Store) UpdateServerHealth(ctx context.Context, serverID uint, status, detail string, checkedAt time.Time) error {
	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", serverID).
		Updates(map[string]any{
			"health_status":     status,
			"health_error":      detail,
			"health_checked_at": checkedAt.UTC(),
		}).Error
}

func (s *Store) SaveServerOAuthTokens(
	ctx context.Context,
	serverID uint,
	accessToken, refreshToken string,
	tokenExpiry, connectedAt *time.Time,
	lastError string,
) error {
	updates := map[string]any{
		"oauth_access_token":  accessToken,
		"oauth_refresh_token": refreshToken,
		"oauth_last_error":    lastError,
	}
	if tokenExpiry == nil {
		updates["oauth_token_expiry"] = nil
	} else {
		updates["oauth_token_expiry"] = tokenExpiry.UTC()
	}
	if connectedAt == nil {
		updates["oauth_connected_at"] = nil
	} else {
		updates["oauth_connected_at"] = connectedAt.UTC()
	}

	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", serverID).
		Updates(updates).Error
}

func (s *Store) ClearServerOAuthTokens(ctx context.Context, serverID uint) error {
	return s.db.WithContext(ctx).Model(&models.MCPServer{}).
		Where("id = ?", serverID).
		Updates(map[string]any{
			"oauth_access_token":  "",
			"oauth_refresh_token": "",
			"oauth_token_expiry":  nil,
			"oauth_connected_at":  nil,
			"oauth_last_error":    "",
		}).Error
}

func (s *Store) CreateAuditLog(ctx context.Context, entry *models.AuditLog) error {
	return s.db.WithContext(ctx).Create(entry).Error
}

// DeleteAuditLogs removes audit entries, optionally limited to one project.
// A nil projectID intentionally clears the complete audit history.
func (s *Store) DeleteAuditLogs(ctx context.Context, projectID *uint) (int64, error) {
	query := s.db.WithContext(ctx).Model(&models.AuditLog{})
	if projectID != nil {
		query = query.Where("project_id = ?", *projectID)
	}

	result := query.Delete(&models.AuditLog{})
	return result.RowsAffected, result.Error
}

func (s *Store) CreatePerformanceMetric(ctx context.Context, metric *models.PerformanceMetric) error {
	// A struct insert replaces false with the GORM default true.
	return s.db.WithContext(ctx).Model(&models.PerformanceMetric{}).Create(map[string]any{
		"project_id": metric.ProjectID, "server_id": metric.ServerID, "transport": metric.Transport, "operation": metric.Operation,
		"request_bytes": metric.RequestBytes, "response_bytes": metric.ResponseBytes, "latency_ms": metric.LatencyMS,
		"success": metric.Success, "error_detail": metric.ErrorDetail, "created_at": time.Now().UTC(),
	}).Error
}

func (s *Store) CreateInstalledPackage(ctx context.Context, pkg *models.InstalledPackage) error {
	return s.db.WithContext(ctx).Create(pkg).Error
}

func (s *Store) GetInstalledPackageByCatalog(ctx context.Context, catalogItemID, version string) (*models.InstalledPackage, error) {
	var pkg models.InstalledPackage
	err := s.db.WithContext(ctx).
		Where("catalog_item_id = ? AND version = ?", catalogItemID, version).
		First(&pkg).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	return &pkg, err
}

func (s *Store) GetInstalledPackage(ctx context.Context, packageID uint) (*models.InstalledPackage, error) {
	var pkg models.InstalledPackage
	err := s.db.WithContext(ctx).
		Preload("ProjectInstances").
		First(&pkg, packageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}

	return &pkg, err
}

func (s *Store) ListInstalledPackages(ctx context.Context) ([]models.InstalledPackage, error) {
	var packages []models.InstalledPackage
	err := s.db.WithContext(ctx).
		Preload("ProjectInstances").
		Order("id asc").
		Find(&packages).Error
	return packages, err
}

func (s *Store) UpdateInstalledPackage(ctx context.Context, pkg *models.InstalledPackage) error {
	return s.db.WithContext(ctx).
		Model(&models.InstalledPackage{}).
		Where("id = ?", pkg.ID).
		Updates(map[string]any{
			"name":             pkg.Name,
			"runtime_type":     pkg.RuntimeType,
			"source_type":      pkg.SourceType,
			"install_strategy": pkg.InstallStrategy,
			"install_dir":      pkg.InstallDir,
			"entry_point":      pkg.EntryPoint,
			"status":           pkg.Status,
			"last_error":       pkg.LastError,
			"installed_at":     pkg.InstalledAt,
		}).Error
}

func (s *Store) DeleteInstalledPackage(ctx context.Context, packageID uint) error {
	return s.db.WithContext(ctx).Delete(&models.InstalledPackage{}, packageID).Error
}

func (s *Store) CreateProjectPackageInstance(ctx context.Context, instance *models.ProjectPackageInstance) error {
	return s.db.WithContext(ctx).Create(instance).Error
}

func (s *Store) ListProjectPackageInstances(ctx context.Context, projectID uint) ([]models.ProjectPackageInstance, error) {
	var instances []models.ProjectPackageInstance
	err := s.db.WithContext(ctx).
		Preload("InstalledPackage").
		Where("project_id = ?", projectID).
		Order("id asc").
		Find(&instances).Error
	return instances, err
}

func (s *Store) ListAuditLogs(ctx context.Context, projectID *uint, limit int) ([]models.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}

	var logs []models.AuditLog
	query := s.db.WithContext(ctx).Model(&models.AuditLog{})
	if projectID != nil {
		query = query.Where("project_id = ?", *projectID)
	}

	subQuery := query.Order("id desc").Limit(limit)
	err := s.db.WithContext(ctx).
		Table("(?) as audit_logs", subQuery).
		Order("id asc").
		Find(&logs).Error
	return logs, err
}

func (s *Store) ListPerformanceMetrics(ctx context.Context, projectID *uint, since time.Time) ([]models.PerformanceMetric, error) {
	var metrics []models.PerformanceMetric
	query := s.db.WithContext(ctx).
		Model(&models.PerformanceMetric{}).
		Where("created_at >= ?", since.UTC()).
		Order("created_at asc")
	if projectID != nil {
		query = query.Where("project_id = ?", *projectID)
	}
	err := query.Find(&metrics).Error
	return metrics, err
}

func (s *Store) ListRecentPerformanceFailures(
	ctx context.Context,
	projectID *uint,
	since time.Time,
	limit int,
) ([]models.PerformanceMetric, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}

	var metrics []models.PerformanceMetric
	query := s.db.WithContext(ctx).
		Model(&models.PerformanceMetric{}).
		Where("created_at >= ?", since.UTC()).
		Where("success = ?", false).
		Order("created_at desc").
		Limit(limit)
	if projectID != nil {
		query = query.Where("project_id = ?", *projectID)
	}
	err := query.Find(&metrics).Error
	return metrics, err
}

// MigratePolicyBoxProject keeps legacy tables/configuration untouched. The
// conditional update rotates credentials and pauses the project atomically;
// an ordinary project cannot be changed by retrying a migration request.
func (s *Store) MigratePolicyBoxProject(ctx context.Context, projectID uint) error {
	token, err := NewProjectBearerToken()
	if err != nil {
		return err
	}
	result := s.db.WithContext(ctx).Model(&models.Project{}).
		Where("id = ? AND identity_verification = ?", projectID, true).
		Updates(map[string]any{"identity_verification": false, "bearer_auth_enabled": true, "bearer_token": token, "is_paused": true})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("project does not require PolicyBox migration")
	}
	return nil
}
