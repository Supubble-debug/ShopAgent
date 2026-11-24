package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"golang.org/x/crypto/bcrypt"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	username := strings.TrimSpace(request.Username)
	if username == "" || request.Password == "" {
		writeError(w, http.StatusBadRequest, "empty_credential", "账号和密码不能为空")
		return
	}
	account, passwordHash, ok := s.store.GetAccountByUsername(r.Context(), username)
	if !ok || !verifyPassword(passwordHash, request.Password) {
		writeError(w, http.StatusUnauthorized, "invalid_credential", "账号或密码错误")
		return
	}
	if shouldUpgradePasswordHash(passwordHash) {
		if upgraded, err := hashPassword(request.Password); err == nil {
			s.store.UpdateAccountPasswordHash(r.Context(), account.AccountID, upgraded)
		}
	}
	token, err := s.store.CreateAuthToken(r.Context(), account.AccountID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create_token_failed", "登录失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "account": account})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	username := strings.TrimSpace(request.Username)
	displayName := strings.TrimSpace(request.DisplayName)
	if displayName == "" {
		displayName = username
	}
	if err := validateRegisterInput(username, request.Password, displayName); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_register_input", err.Error())
		return
	}
	if _, _, ok := s.store.GetAccountByUsername(r.Context(), username); ok {
		writeError(w, http.StatusConflict, "username_exists", "账号已存在")
		return
	}
	passwordHash, err := hashPassword(request.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "hash_password_failed", "注册失败")
		return
	}
	account, err := s.store.CreateAccount(r.Context(), domain.AccountCreateInput{
		Username:     username,
		PasswordHash: passwordHash,
		DisplayName:  displayName,
		Role:         domain.AccountRoleUser,
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			writeError(w, http.StatusConflict, "username_exists", "账号已存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "create_account_failed", "注册失败")
		return
	}
	token, err := s.store.CreateAuthToken(r.Context(), account.AccountID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create_token_failed", "注册成功但登录失败")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "account": account})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	writeJSON(w, http.StatusOK, account)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token != "" {
		s.store.DeleteAuthToken(r.Context(), token)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAccountProfile(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, account)
		return
	}
	var request struct {
		DisplayName string `json:"display_name"`
		Nickname    string `json:"nickname"`
		AvatarURL   string `json:"avatar_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	displayName := strings.TrimSpace(request.DisplayName)
	if displayName == "" {
		displayName = strings.TrimSpace(request.Nickname)
	}
	if displayName == "" && strings.TrimSpace(request.AvatarURL) == "" {
		writeError(w, http.StatusBadRequest, "empty_profile", "昵称或头像不能为空")
		return
	}
	if displayName != "" && len([]rune(displayName)) > 24 {
		writeError(w, http.StatusBadRequest, "bad_display_name", "昵称最多 24 个字符")
		return
	}
	updated, ok := s.store.UpdateAccountProfile(r.Context(), account.AccountID, displayName, request.AvatarURL)
	if !ok {
		writeError(w, http.StatusNotFound, "account_not_found", "账号不存在")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAccountContact(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	var request struct {
		Phone string `json:"phone"`
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	phone := strings.TrimSpace(request.Phone)
	email := strings.TrimSpace(request.Email)
	if len([]rune(phone)) > 32 || len([]rune(email)) > 128 {
		writeError(w, http.StatusBadRequest, "bad_contact", "手机号或邮箱过长")
		return
	}
	if email != "" && (!strings.Contains(email, "@") || strings.Contains(email, " ")) {
		writeError(w, http.StatusBadRequest, "bad_email", "邮箱格式不正确")
		return
	}
	updated, ok := s.store.UpdateAccountContact(r.Context(), account.AccountID, phone, email)
	if !ok {
		writeError(w, http.StatusNotFound, "account_not_found", "账号不存在")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	if !s.store.DeleteAccount(r.Context(), account.AccountID) {
		writeError(w, http.StatusInternalServerError, "delete_account_failed", "删除账号失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	if err := r.ParseMultipartForm(3 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "bad_upload", "头像上传请求不合法")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing_file", "请选择头像文件")
		return
	}
	defer file.Close()
	if header.Size > 2<<20 {
		writeError(w, http.StatusBadRequest, "file_too_large", "头像不能超过 2MB")
		return
	}
	buffer, err := io.ReadAll(io.LimitReader(file, 2<<20+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_file_failed", "读取头像失败")
		return
	}
	mimeType := http.DetectContentType(buffer)
	ext := ".jpg"
	switch mimeType {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		writeError(w, http.StatusBadRequest, "bad_image_type", "头像仅支持 JPG、PNG 或 WebP")
		return
	}
	root := avatarUploadRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "mkdir_failed", "保存头像失败")
		return
	}
	filename := account.AccountID + "_" + time.Now().Format("20060102150405") + ext
	if err := os.WriteFile(filepath.Join(root, filename), buffer, 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, "save_file_failed", "保存头像失败")
		return
	}
	url := "/api/v1/uploads/avatar/" + filename
	writeJSON(w, http.StatusOK, map[string]any{
		"url":       url,
		"mime_type": mimeType,
		"size":      len(buffer),
	})
}

func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func verifyPassword(storedHash string, password string) bool {
	storedHash = strings.TrimSpace(storedHash)
	if strings.HasPrefix(storedHash, "$2a$") || strings.HasPrefix(storedHash, "$2b$") || strings.HasPrefix(storedHash, "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(password)) == nil
	}
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:]) == storedHash
}

func shouldUpgradePasswordHash(storedHash string) bool {
	return !strings.HasPrefix(strings.TrimSpace(storedHash), "$2")
}

func validateRegisterInput(username string, password string, displayName string) error {
	if username == "" || password == "" {
		return errText("账号和密码不能为空")
	}
	if len([]rune(username)) < 3 || len([]rune(username)) > 32 {
		return errText("账号长度需要在 3 到 32 个字符之间")
	}
	for _, item := range username {
		if (item >= 'a' && item <= 'z') || (item >= 'A' && item <= 'Z') || (item >= '0' && item <= '9') || item == '_' || item == '-' {
			continue
		}
		return errText("账号只能包含字母、数字、下划线和短横线")
	}
	if len([]rune(password)) < 8 || len([]rune(password)) > 64 {
		return errText("密码长度需要在 8 到 64 个字符之间")
	}
	if len([]rune(displayName)) > 32 {
		return errText("昵称不能超过 32 个字符")
	}
	return nil
}

func avatarUploadRoot() string {
	if root := strings.TrimSpace(os.Getenv("AVATAR_UPLOAD_ROOT")); root != "" {
		return root
	}
	return filepath.Join(".", "uploads", "avatar")
}
