package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/config"
)

func TestManagedBlobAuthentication(t *testing.T) {
	id := newUUID()
	key := sha256.Sum256([]byte("test master"))
	salt := sha256.Sum256([]byte(id))
	plain := []byte("authenticated image bytes")
	stored, err := sealBlob(key, id, salt[:], plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := openBlob(key, id, salt[:], stored)
	if err != nil || !bytes.Equal(got, plain) || bytes.Contains(stored, plain) {
		t.Fatalf("密文往返失败: %v", err)
	}
	for i := range stored {
		damaged := bytes.Clone(stored)
		damaged[i] ^= 1
		if _, err := openBlob(key, id, salt[:], damaged); err == nil {
			t.Fatalf("偏移 %d 处篡改未检出", i)
		}
	}
	if _, err := openBlob(key, newUUID(), salt[:], stored); err == nil {
		t.Fatal("不同 blob 接受了同一份密文")
	}
}

func TestManagedTicket(t *testing.T) {
	secret := sha256.Sum256([]byte("test ticket"))
	id := newUUID()
	now := time.Unix(1000, 0)
	token, err := signTicket(secret, browserTicket{id, 42, 1, now.Unix() + 300, true})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := verifyTicket(secret, id, token)
	if err != nil || grant.validAt(now) != nil || grant.validAt(now.Add(5*time.Minute)) == nil || !grant.Download {
		t.Fatalf("票据时限或下载标志异常: %+v %v", grant, err)
	}
	if _, err := verifyTicket(secret, newUUID(), token); err == nil {
		t.Fatal("跨资源票据被接受")
	}
	if _, err := verifyTicket(secret, id, token+"A"); err == nil {
		t.Fatal("篡改票据被接受")
	}
}

func TestManagedImageProbe(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	var p, j bytes.Buffer
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		data          []byte
		mime          string
		width, height int32
	}{
		{p.Bytes(), "image/png", 3, 2}, {j.Bytes(), "image/jpeg", 3, 2}, {webp, "image/webp", 1, 1},
		{p.Bytes()[:33], "", 0, 0}, {[]byte("image/png"), "", 0, 0}, {webp[:21], "", 0, 0}, {nil, "", 0, 0},
	} {
		info, err := probeImage(tc.data)
		if (err == nil) != (tc.mime != "") || info.mime != tc.mime || info.width != tc.width || info.height != tc.height {
			t.Fatalf("预期 %s %dx%d: %+v err=%v", tc.mime, tc.width, tc.height, info, err)
		}
	}
}

func TestManagedProductionKeys(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("MEDIA_MASTER_KEY", "")
	t.Setenv("MEDIA_TICKET_SECRET", "")
	if _, err := config.Load(); err == nil {
		t.Fatal("缺少主密钥仍可启动")
	}
	t.Setenv("MEDIA_MASTER_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if _, err := config.Load(); err == nil {
		t.Fatal("缺少票据密钥仍可启动")
	}
	t.Setenv("MEDIA_TICKET_SECRET", "not-hex")
	if _, err := config.Load(); err == nil {
		t.Fatal("接受了无效票据密钥")
	}
	t.Setenv("MEDIA_TICKET_SECRET", "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210")
	if _, err := config.Load(); err != nil {
		t.Fatal(err)
	}
}

func TestManagedBlobPathsAndFencing(t *testing.T) {
	base := t.TempDir()
	id := newUUID()
	lost := errors.New("旧代次")
	if err := writeBlob(base, id, []byte("sealed"), func() error { return lost }); !errors.Is(err, lost) {
		t.Fatalf("写盘后失去代次: %v", err)
	}
	dir := filepath.Join(base, managedDir)
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("失效代次留下文件: %v %v", files, err)
	}
	if err := writeBlob(base, id, []byte("sealed"), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := readBlob(base, id, "../invalid.afvblob"); err == nil {
		t.Fatal("接受了无效对象路径")
	}
	if err := purgeBlob(base, id); err != nil {
		t.Fatal(err)
	}
	files, err = os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("清理后仍有密文: %v %v", files, err)
	}
}
