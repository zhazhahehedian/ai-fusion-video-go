package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type ManagedService struct {
	db             *sql.DB
	base           string
	master, ticket [32]byte
}

func NewManagedService(db *sql.DB, base string, master, ticket [32]byte) *ManagedService {
	return &ManagedService{db: db, base: base, master: master, ticket: ticket}
}

type LocalStorage struct {
	ID   int64
	Path string
}

func invalidStorage() error {
	return apperr.Coded(400, "MEDIA_STORAGE_CONFIGURATION_INVALID", "需要唯一已启用、配置了根目录的默认本地存储")
}

func DefaultLocalStorage(ctx context.Context, q *sqlcdb.Queries) (LocalStorage, error) {
	rows, err := q.ListManagedStorageChoices(ctx)
	if err != nil || len(rows) == 0 {
		return LocalStorage{}, err
	}
	var selected LocalStorage
	for _, row := range rows {
		if row.IsDefault != 1 || row.Status != 1 {
			continue
		}
		path := strings.TrimSpace(row.BasePath.String)
		if selected.ID != 0 || strings.TrimSpace(row.Type) != "local" || path == "" {
			return LocalStorage{}, invalidStorage()
		}
		selected = LocalStorage{row.ID, path}
	}
	if selected.ID == 0 {
		return LocalStorage{}, invalidStorage()
	}
	return selected, nil
}

func (s *ManagedService) historicalPath(ctx context.Context, id int64) (string, error) {
	if id == 0 {
		return s.base, nil
	}
	row, err := sqlcdb.New(s.db).GetManagedStorageByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", invalidStorage()
	}
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(row.BasePath.String)
	if strings.TrimSpace(row.Type) != "local" || path == "" {
		return "", invalidStorage()
	}
	return path, nil
}

// ImageIntake 由受信任的生成执行器构造。RequestID 在创建用户范围内唯一。
type ImageIntake struct {
	UserID    int64
	ProjectID *int64
	RequestID string
}

var intakeKey = regexp.MustCompile(`^[A-Za-z0-9:_./-]{1,128}$`)

type ingestAttempt struct {
	resource, blob, base string
	epoch                int64
	ready                bool
}

func (s *ManagedService) IngestImage(ctx context.Context, in ImageIntake, data []byte) (string, error) {
	if in.UserID <= 0 || (in.ProjectID != nil && *in.ProjectID <= 0) || !intakeKey.MatchString(in.RequestID) {
		return "", apperr.BadRequest("无效的托管图片入库身份或幂等键")
	}
	info, err := probeImage(data)
	if err != nil {
		return "", err
	}
	project := sql.NullInt64{}
	if in.ProjectID != nil {
		project = sql.NullInt64{Int64: *in.ProjectID, Valid: true}
	}
	hash := sha256.Sum256(data)
	content := hex.EncodeToString(hash[:])
	scope := sha256.Sum256([]byte(fmt.Sprintf("IMAGE:%d:%d:%s", in.UserID, project.Int64, content)))
	requestDigest := hex.EncodeToString(scope[:])
	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	a := ingestAttempt{resource: newUUID(), blob: newUUID(), epoch: 1}
	err = withTx(ctx, s.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		if err := lockIntakeOwner(ctx, q, in.UserID, project); err != nil {
			return err
		}
		row, err := q.LockManagedIntake(ctx, sqlcdb.LockManagedIntakeParams{CreatedBy: in.UserID, RequestID: in.RequestID})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			err = q.InsertManagedImage(ctx, sqlcdb.InsertManagedImageParams{
				ID: a.resource, ProjectID: project, OwnerID: in.UserID, CreatedBy: in.UserID, RequestID: in.RequestID,
				RequestHash: requestDigest, MimeType: info.mime, OriginalName: a.resource + "." + info.extension,
				ByteSize: int64(len(data)), ContentHash: content,
				Width: sql.NullInt32{Int32: info.width, Valid: true}, Height: sql.NullInt32{Int32: info.height, Valid: true},
			})
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if row.RequestHash != requestDigest || row.ContentHash != content {
				return apperr.Coded(409, "MEDIA_REQUEST_CONFLICT", "同一入库键的图片内容或归属不同")
			}
			a.resource = row.ID
			switch row.State {
			case "READY":
				a.ready = true
				return nil
			case "STAGING":
				now, err := q.DatabaseNow(ctx)
				if err != nil {
					return err
				}
				if row.LeaseUntil.Valid && row.LeaseUntil.Time.After(now) {
					return apperr.Coded(409, "MEDIA_INGEST_IN_PROGRESS", "图片正在入库")
				}
				if err := requireEpoch(q.OrphanManagedBlob(ctx, row.BlobID.String)); err != nil {
					return err
				}
			case "FAILED":
				// 失败的代次已封存，新代次总是分配独立的 blob。
			default:
				return apperr.Conflict("资源状态不允许再次入库")
			}
			a.epoch = row.IngestEpoch + 1
		}
		storage, err := DefaultLocalStorage(ctx, q)
		if err != nil {
			return err
		}
		a.base = storage.Path
		if storage.ID == 0 {
			a.base = s.base
		}
		if err := q.BeginManagedEpoch(ctx, sqlcdb.BeginManagedEpochParams{ID: a.resource, IngestEpoch: a.epoch, BlobID: a.blobID()}); err != nil {
			return err
		}
		return q.InsertManagedBlob(ctx, sqlcdb.InsertManagedBlobParams{
			ID: a.blob, ResourceID: a.resource, IngestEpoch: a.epoch, StorageConfigID: storage.ID,
			ObjectKey: objectKey(a.blob), KeysetBytes: salt[:],
		})
	})
	if err != nil {
		return "", err
	}
	if !a.ready {
		if err := s.storeAttempt(ctx, a, in.UserID, project, salt[:], data); err != nil {
			// 即使提交确认丢失，也只有仍为 STAGING 的当前代次能被标记失败、清理。
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return "", errors.Join(err, s.abortAttempt(cleanup, a))
		}
	}
	return "media://" + a.resource, nil
}

func (a ingestAttempt) blobID() sql.NullString { return sql.NullString{String: a.blob, Valid: true} }

func lockIntakeOwner(ctx context.Context, q *sqlcdb.Queries, user int64, project sql.NullInt64) error {
	if _, err := q.LockImageSubmitter(ctx, user); errors.Is(err, sql.ErrNoRows) {
		return apperr.Forbidden("媒体创建用户已失效")
	} else if err != nil {
		return err
	}
	if project.Valid {
		_, err := q.LockOwnedProjectByID(ctx, sqlcdb.LockOwnedProjectByIDParams{ID: project.Int64, OwnerID: user})
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.Forbidden("无权在该项目登记媒体")
		}
		return err
	}
	return nil
}

func (s *ManagedService) storeAttempt(ctx context.Context, a ingestAttempt, user int64, project sql.NullInt64, salt, plain []byte) error {
	if err := s.purgeOrphans(ctx, a.resource); err != nil {
		return err
	}
	stored, err := sealBlob(s.master, a.blob, salt, plain)
	if err != nil {
		return err
	}
	err = writeBlob(a.base, a.blob, stored, func() error {
		n, err := sqlcdb.New(s.db).CountCurrentManagedEpoch(ctx, sqlcdb.CountCurrentManagedEpochParams{ID: a.resource, IngestEpoch: a.epoch, BlobID: a.blobID()})
		return requireEpoch(n, err)
	})
	if err != nil {
		return err
	}
	return withTx(ctx, s.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		if err := lockIntakeOwner(ctx, q, user, project); err != nil {
			return err
		}
		n, err := q.MarkManagedReady(ctx, sqlcdb.MarkManagedReadyParams{ID: a.resource, IngestEpoch: a.epoch, BlobID: a.blobID()})
		if err := requireEpoch(n, err); err != nil {
			return err
		}
		n, err = q.CompleteManagedBlob(ctx, sqlcdb.CompleteManagedBlobParams{ID: a.blob, StoredBytes: sql.NullInt64{Int64: int64(len(stored)), Valid: true}})
		return requireEpoch(n, err)
	})
}

func requireEpoch(n int64, err error) error {
	if err != nil {
		return err
	}
	if n != 1 {
		return apperr.Conflict("媒体入库代次已经失效")
	}
	return nil
}

func (s *ManagedService) abortAttempt(ctx context.Context, a ingestAttempt) error {
	err := withTx(ctx, s.db, func(tx *sql.Tx) error {
		q := sqlcdb.New(tx)
		n, err := q.FailManagedEpoch(ctx, sqlcdb.FailManagedEpochParams{ID: a.resource, IngestEpoch: a.epoch, BlobID: a.blobID()})
		if err != nil || n == 0 {
			return err
		}
		return requireEpoch(q.OrphanManagedBlob(ctx, a.blob))
	})
	if err != nil {
		return err
	}
	return s.purgeOrphans(ctx, a.resource)
}

func (s *ManagedService) purgeOrphans(ctx context.Context, id string) error {
	q := sqlcdb.New(s.db)
	rows, err := q.ListManagedOrphans(ctx, id)
	if err != nil {
		return err
	}
	for _, row := range rows {
		base, err := s.historicalPath(ctx, row.StorageConfigID)
		if err != nil {
			return err
		}
		if err := purgeBlob(base, row.ID); err != nil {
			return err
		}
		if err := q.MarkManagedBlobPurged(ctx, row.ID); err != nil {
			return err
		}
	}
	return nil
}
