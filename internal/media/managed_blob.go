package media

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"regexp"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	_ "golang.org/x/image/webp"
)

const (
	maxImageBytes  = 32 << 20
	maxImagePixels = 16 << 20
	blobHeader     = "AFVBLB\x01"
	managedDir     = ".afv-managed"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type imageInfo struct {
	mime, extension string
	width, height   int32
}

func probeImage(data []byte) (imageInfo, error) {
	if len(data) == 0 || len(data) > maxImageBytes {
		return imageInfo{}, apperr.BadRequest("图片为空或超过 32 MiB")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImagePixels/cfg.Height {
		return imageInfo{}, apperr.BadRequest("图片头无效或像素数超过限制")
	}
	var ext string
	switch format {
	case "png", "webp":
		ext = format
	case "jpeg":
		ext = "jpg"
	default:
		return imageInfo{}, apperr.BadRequest("仅支持 PNG、JPEG 和 WebP")
	}
	// 尺寸检查先于完整解码，截断文件不能只凭正确的文件头入库。
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return imageInfo{}, apperr.BadRequest("图片内容损坏")
	}
	return imageInfo{"image/" + format, ext, int32(cfg.Width), int32(cfg.Height)}, nil
}

func blobAEAD(master [32]byte, id string, salt []byte) (cipher.AEAD, error) {
	if len(salt) != 32 || !uuidPattern.MatchString(id) {
		return nil, errors.New("密文对象元数据无效")
	}
	// keyset_bytes 保存每个 blob 的独立随机盐，主密钥只存在于进程配置。
	material := append([]byte("afv-blob-key-v1:"+id+":"), salt...)
	key := hmac.New(sha256.New, master[:])
	if _, err := key.Write(material); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func sealBlob(master [32]byte, id string, salt, plain []byte) ([]byte, error) {
	aead, err := blobAEAD(master, id, salt)
	if err != nil {
		return nil, err
	}
	return aead.Seal([]byte(blobHeader), nil, plain, []byte(blobHeader+id)), nil
}

func openBlob(master [32]byte, id string, salt, stored []byte) ([]byte, error) {
	if !bytes.HasPrefix(stored, []byte(blobHeader)) {
		return nil, errors.New("托管图片密文头无效")
	}
	aead, err := blobAEAD(master, id, salt)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, nil, stored[len(blobHeader):], []byte(blobHeader+id))
}

func objectKey(id string) string { return id + ".afvblob" }

func removeIfPresent(root *os.Root, name string) error {
	err := root.Remove(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeBlob(base, id string, data []byte, current func() error) (err error) {
	if !uuidPattern.MatchString(id) {
		return errors.New("密文标识无效")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := root.Mkdir(managedDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	key := managedDir + "/" + objectKey(id)
	tmp := key + ".tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeIfPresent(root, tmp)) }()
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	// 接管者清理的是旧代次的临时名；迟到的写入者在 rename 前核实代次。
	if err := current(); err != nil {
		return err
	}
	if err := root.Rename(tmp, key); err != nil {
		return err
	}
	dir, err := root.Open(managedDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func purgeBlob(base, id string) (err error) {
	if !uuidPattern.MatchString(id) {
		return errors.New("密文标识无效")
	}
	root, err := os.OpenRoot(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	// 必须先删除临时名，阻止已失效的 writer 在删除最终文件后执行 rename。
	key := managedDir + "/" + objectKey(id)
	if err := removeIfPresent(root, key+".tmp"); err != nil {
		return err
	}
	return removeIfPresent(root, key)
}

func readBlob(base, id, key string) (data []byte, err error) {
	if !uuidPattern.MatchString(id) || key != objectKey(id) {
		return nil, errors.New("托管密文路径无效")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.Open(managedDir + "/" + key)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	const limit = maxImageBytes + len(blobHeader) + 28
	data, err = io.ReadAll(io.LimitReader(file, int64(limit+1)))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("密文长度超出上限 %d", limit)
	}
	return data, nil
}
