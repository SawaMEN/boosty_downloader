package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// JSON history lacks the SQL index's independent file checks. Verify the
// staged hardlinks through regular, no-follow descriptors before publication.
// Legacy manifests without a hash remain restorable, with size checked when
// recorded. Never invent a digest for historical data without one.
func verifyRevisionRestoreMedia(stage string, man ArchiveManifest) error {
	seen := make(map[string]bool, len(man.Assets))
	for _, asset := range man.Assets {
		if !safeArchivePart(asset.Filename) || asset.Size < 0 || seen[asset.Filename] {
			return fmt.Errorf("некорректный или повторяющийся файл в манифесте версии: %q", asset.Filename)
		}
		seen[asset.Filename] = true
		if err := verifyRevisionRestoreAsset(stage, asset); err != nil {
			return fmt.Errorf("повреждённый файл исторической версии %q: %w", asset.Filename, err)
		}
	}
	return nil
}

func verifyRevisionRestoreAsset(stage string, asset ArchiveAsset) error {
	file, err := openArchiveRegular(stage, "media/"+asset.Filename)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > maxArchiveMediaSize ||
		((asset.Size > 0 || asset.SHA256 != "") && info.Size() != asset.Size) {
		return fmt.Errorf("размер не совпадает с манифестом или превышает лимит")
	}
	if asset.SHA256 == "" {
		return nil
	}
	if len(asset.SHA256) != 64 {
		return fmt.Errorf("некорректная контрольная сумма")
	}
	if _, err := hex.DecodeString(asset.SHA256); err != nil {
		return fmt.Errorf("некорректная контрольная сумма")
	}
	digest := sha256.New()
	size, err := io.Copy(digest, io.LimitReader(file, maxArchiveMediaSize+1))
	if err != nil {
		return err
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if size != info.Size() || after.Size() != info.Size() ||
		!after.ModTime().Equal(info.ModTime()) ||
		!strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), asset.SHA256) {
		return fmt.Errorf("SHA-256 не совпадает или файл изменился во время проверки")
	}
	return nil
}
