package task

import (
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
)

// uploadDirName is the task subdirectory uploads land in, dotted to stay
// clear of repo directories.
const uploadDirName = ".uploads"

// UploadDir returns where a task's uploads are saved.
func UploadDir(taskDir string) string {
	return filepath.Join(taskDir, uploadDirName)
}

// newUploadToken returns a fresh upload token: 32 random bytes, URL-safe.
func newUploadToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// EnsureUploadToken returns the upload token in dir's task.json, creating one
// only for an older task that has none, so a handed-out link keeps working.
func EnsureUploadToken(dir string) (string, error) {
	if f, err := Read(dir); err != nil {
		return "", err
	} else if f.UploadToken != "" {
		return f.UploadToken, nil
	}
	token, err := newUploadToken()
	if err != nil {
		return "", err
	}
	f, err := Update(dir, func(f *File) {
		if f.UploadToken == "" {
			f.UploadToken = token
		}
	})
	if err != nil {
		return "", err
	}
	return f.UploadToken, nil
}
