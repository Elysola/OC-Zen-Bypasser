package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"go.etcd.io/bbolt"
)

var ErrNotFound = errors.New("key not found")

type Key struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Token    string    `json:"-"`
	Models   []string  `json:"models"`
	Enabled  bool      `json:"enabled"`
	Created  time.Time `json:"created,omitempty"`
	LastUsed time.Time `json:"lastUsed,omitempty"`
}

type View struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hint     string    `json:"hint"`
	Models   []string  `json:"models"`
	Enabled  bool      `json:"enabled"`
	Created  time.Time `json:"created,omitempty"`
	LastUsed time.Time `json:"lastUsed,omitempty"`
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func redact(token string) string {
	runes := []rune(token)
	if len(runes) < 9 {
		return "****"
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

func (k Key) View() View {
	return View{
		ID:       k.ID,
		Name:     k.Name,
		Hint:     redact(k.Token),
		Models:   k.Models,
		Enabled:  k.Enabled,
		Created:  k.Created,
		LastUsed: k.LastUsed,
	}
}

type Store struct {
	db *bbolt.DB
}

var bKeys = []byte("keys")

func OpenStore(path string) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	if err := db.Update(func(tx *bbolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bKeys)
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Seed inserts any config keys that don't already exist. Used at startup only.
func (s *Store) Seed(keys []Key) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bKeys)
		for _, k := range keys {
			if k.Token == "" {
				continue
			}
			if b.Get([]byte(k.Token)) != nil {
				continue
			}
			if k.Created.IsZero() {
				k.Created = time.Now()
			}
			if k.ID == "" {
				k.ID = newID()
			}
			if err := putKey(b, k); err != nil {
				return err
			}
		}
		return nil
	})
}

func putKey(b *bbolt.Bucket, k Key) error {
	buf, err := json.Marshal(k)
	if err != nil {
		return err
	}
	return b.Put([]byte(k.Token), buf)
}

func (s *Store) Validate(token string) (*Key, error) {
	if token == "" {
		return nil, ErrNotFound
	}
	var k Key
	err := s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bKeys)
		raw := b.Get([]byte(token))
		if raw == nil {
			return ErrNotFound
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			return err
		}
		if !k.Enabled {
			return errors.New("key disabled")
		}
		k.Token = token // Token 不入 JSON，重写前补回
		k.LastUsed = time.Now()
		return putKey(b, k)
	})
	if err != nil {
		return nil, err
	}
	return &k, nil
}

func (s *Store) List() ([]View, error) {
	var out []View
	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bKeys)
		return b.ForEach(func(k, v []byte) error {
			var key Key
			if err := json.Unmarshal(v, &key); err != nil {
				return err
			}
			out = append(out, key.View())
			return nil
		})
	})
	return out, err
}

func (s *Store) Add(k Key) error {
	if k.Token == "" {
		return errors.New("token required")
	}
	if len([]rune(k.Token)) < 9 {
		return errors.New("token must be at least 9 characters")
	}
	if k.Created.IsZero() {
		k.Created = time.Now()
	}
	if k.ID == "" {
		k.ID = newID()
	}
	return s.db.Update(func(tx *bbolt.Tx) error {
		return putKey(tx.Bucket(bKeys), k)
	})
}

func (s *Store) Update(id, name string, models []string, enabled bool) error {
	return s.findByID(id, func(b *bbolt.Bucket, k *Key) error {
		if name != "" {
			k.Name = name
		}
		k.Models = models
		k.Enabled = enabled
		return putKey(b, *k)
	})
}

func (s *Store) SetEnabled(id string, enabled bool) error {
	return s.findByID(id, func(b *bbolt.Bucket, k *Key) error {
		k.Enabled = enabled
		return putKey(b, *k)
	})
}

func (s *Store) Delete(id string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bKeys)
		var toDel []byte
		err := b.ForEach(func(tk, v []byte) error {
			var k Key
			if err := json.Unmarshal(v, &k); err != nil {
				return err
			}
			if k.ID == id {
				toDel = append([]byte(nil), tk...)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if toDel == nil {
			return ErrNotFound
		}
		return b.Delete(toDel)
	})
}

func (s *Store) findByID(id string, fn func(b *bbolt.Bucket, k *Key) error) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bKeys)
		return b.ForEach(func(tk, v []byte) error {
			var k Key
			if err := json.Unmarshal(v, &k); err != nil {
				return err
			}
			if k.ID == id {
				return fn(b, &k)
			}
			return nil
		})
	})
}
