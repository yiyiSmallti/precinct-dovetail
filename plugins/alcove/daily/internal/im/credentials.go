package im

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"
)

// CredentialStore keeps portable and regular Alcove installations separate.
type CredentialStore struct {
	service string
}

func NewCredentialStore(dir string) CredentialStore {
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realDir
	}
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	scope := sha256.Sum256([]byte(dir))
	return CredentialStore{service: "precinct.dovetail.alcove.daily.im." + hex.EncodeToString(scope[:16])}
}

func validate(channel string, c Credentials) error {
	switch channel {
	case QQ:
		if strings.TrimSpace(c.AppID) == "" || strings.TrimSpace(c.Secret) == "" {
			return errors.New("missing QQ app credentials")
		}
	case WeChat:
		if strings.TrimSpace(c.BotID) == "" || strings.TrimSpace(c.BotToken) == "" {
			return errors.New("missing WeChat bot credentials")
		}
		_, err := weChatBase(c.BaseURL)
		return err
	default:
		return errChannel
	}
	return nil
}
func (s CredentialStore) Save(channel string, c Credentials) error {
	if err := validate(channel, c); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil || keyring.Set(s.service, channel, string(data)) != nil {
		return errors.New("could not save IM credentials in OS keyring")
	}
	return nil
}
func (s CredentialStore) Load(channel string) (Credentials, error) {
	if channel != QQ && channel != WeChat {
		return Credentials{}, errChannel
	}
	data, err := keyring.Get(s.service, channel)
	if errors.Is(err, keyring.ErrNotFound) {
		return Credentials{}, fs.ErrNotExist
	}
	if err != nil {
		return Credentials{}, errors.New("could not read IM credentials from OS keyring")
	}
	var c Credentials
	if json.Unmarshal([]byte(data), &c) != nil || validate(channel, c) != nil {
		return Credentials{}, errors.New("invalid stored IM credentials")
	}
	return c, nil
}
func (s CredentialStore) Delete(channel string) error {
	if channel != QQ && channel != WeChat {
		return errChannel
	}
	err := keyring.Delete(s.service, channel)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return errors.New("could not delete IM credentials from OS keyring")
	}
	return nil
}
