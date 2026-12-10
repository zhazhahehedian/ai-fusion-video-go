package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/resource"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type IssuedAccess struct {
	ResourceID string    `json:"resourceId"`
	URL        string    `json:"url"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Download   bool      `json:"download"`
}

type browserTicket struct {
	ResourceID string `json:"resourceId"`
	UserID     int64  `json:"userId"`
	Version    int32  `json:"version"`
	Exp        int64  `json:"exp"`
	Download   bool   `json:"download"`
}

func ticketDenied() error {
	return apperr.Coded(403, "MEDIA_TICKET_INVALID", "媒体访问凭据已失效，请重新获取")
}

func signTicket(secret [32]byte, grant browserTicket) (string, error) {
	payload, err := json.Marshal(grant)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, secret[:])
	if _, err := mac.Write(payload); err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

func verifyTicket(secret [32]byte, id, token string) (browserTicket, error) {
	var grant browserTicket
	if len(token) > 1024 || strings.ContainsAny(token, "\r\n") {
		return grant, ticketDenied()
	}
	body, signature, ok := strings.Cut(token, ".")
	if !ok {
		return grant, ticketDenied()
	}
	enc := base64.RawURLEncoding.Strict()
	payload, err := enc.DecodeString(body)
	if err != nil {
		return grant, ticketDenied()
	}
	sig, err := enc.DecodeString(signature)
	if err != nil {
		return grant, ticketDenied()
	}
	mac := hmac.New(sha256.New, secret[:])
	if _, err := mac.Write(payload); err != nil {
		return grant, err
	}
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return grant, ticketDenied()
	}
	if err := json.Unmarshal(payload, &grant); err != nil || grant.ResourceID != id {
		return grant, ticketDenied()
	}
	return grant, nil
}

func (g browserTicket) validAt(now time.Time) error {
	if now.Unix() >= g.Exp {
		return ticketDenied()
	}
	return nil
}

func (s *ManagedService) authorized(ctx context.Context, id string, actor int64) (sqlcdb.GetManagedImageAccessRow, error) {
	q := sqlcdb.New(s.db)
	row, err := q.GetManagedImageAccess(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, apperr.NotFound("托管图片不存在")
	}
	if err != nil {
		return row, err
	}
	active, err := q.CountActiveGenerationActor(ctx, actor)
	if err != nil {
		return row, err
	}
	if active == 0 {
		return row, ticketDenied()
	}
	if err := resource.RequireTaskRead(ctx, q, row.OwnerID, row.ProjectID, actor); err != nil {
		return row, err
	}
	switch row.State {
	case "READY":
		return row, nil
	case "DELETED":
		return row, apperr.Coded(410, "MEDIA_DELETED", "媒体资源已删除")
	default:
		return row, apperr.Coded(409, "MEDIA_NOT_READY", "媒体尚未就绪")
	}
}

func (s *ManagedService) IssueAccess(ctx context.Context, id string, actor int64, download bool) (IssuedAccess, error) {
	row, err := s.authorized(ctx, id, actor)
	if err != nil {
		return IssuedAccess{}, err
	}
	now, err := sqlcdb.New(s.db).DatabaseNow(ctx)
	if err != nil {
		return IssuedAccess{}, err
	}
	expiry := now.UTC().Add(5 * time.Minute).Truncate(time.Second)
	token, err := signTicket(s.ticket, browserTicket{row.ID, actor, row.Version, expiry.Unix(), download})
	if err != nil {
		return IssuedAccess{}, err
	}
	return IssuedAccess{row.ID, "/api/media-content/" + row.ID + "?ticket=" + token, expiry, download}, nil
}

type ManagedContent struct {
	MIME, Name string
	Download   bool
	Bytes      []byte
}

func (s *ManagedService) ReadContent(ctx context.Context, id, token string) (ManagedContent, error) {
	grant, err := verifyTicket(s.ticket, id, token)
	if err != nil {
		return ManagedContent{}, err
	}
	now, err := sqlcdb.New(s.db).DatabaseNow(ctx)
	if err != nil {
		return ManagedContent{}, err
	}
	if err := grant.validAt(now); err != nil {
		return ManagedContent{}, err
	}
	access, err := s.authorized(ctx, id, grant.UserID)
	if err != nil {
		return ManagedContent{}, err
	}
	if access.Version != grant.Version {
		return ManagedContent{}, ticketDenied()
	}
	row, err := sqlcdb.New(s.db).GetReadyManagedContent(ctx, sqlcdb.GetReadyManagedContentParams{ID: id, Version: grant.Version})
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedContent{}, ticketDenied()
	}
	if err != nil {
		return ManagedContent{}, err
	}
	base, err := s.historicalPath(ctx, row.StorageConfigID)
	if err != nil {
		return ManagedContent{}, err
	}
	stored, err := readBlob(base, row.BlobID, row.ObjectKey)
	if err != nil {
		return ManagedContent{}, err
	}
	plain, err := openBlob(s.master, row.BlobID, row.KeysetBytes, stored)
	if err != nil {
		return ManagedContent{}, err
	}
	hash := sha256.Sum256(plain)
	if int64(len(plain)) != row.ByteSize || hex.EncodeToString(hash[:]) != row.ContentHash {
		return ManagedContent{}, errors.New("图片解密内容与登记摘要不符")
	}
	return ManagedContent{row.MimeType, row.OriginalName, grant.Download, plain}, nil
}
