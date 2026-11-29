package server

import (
	"encoding/hex"
	"errors"
	"fmt"
)

// Called under Storage.mu: a purge cannot move the directory concurrently.
// Only bounded metadata and stat checks are performed here. Full media hashing
// belongs to the explicit verification action, not the global metadata lock.
func validateTrashRestore(root, base string, job Job) error {
	if info, err := purgeSafePath(root, base); err != nil || info == nil {
		return errors.New("каталог архива отсутствует или небезопасен")
	}
	_, man, err := readArchiveManifestNoFollow(base)
	if err != nil || man.Author != job.Author || man.PostID != job.PostID {
		return errors.New("манифест архива отсутствует, повреждён или принадлежит другой публикации")
	}
	if len(man.Assets) > 5000 {
		return errors.New("слишком много файлов в манифесте архива")
	}
	html, err := openArchiveRegular(base, "index.html")
	if err != nil {
		return errors.New("HTML архива отсутствует или небезопасен")
	}
	info, err := html.Stat()
	closeErr := html.Close()
	if err != nil || closeErr != nil || info.Size() == 0 {
		return errors.New("HTML архива повреждён")
	}
	seen := make(map[string]bool, len(man.Assets))
	for _, asset := range man.Assets {
		if !safeArchivePart(asset.Filename) || asset.Size < 0 || seen[asset.Filename] {
			return errors.New("манифест содержит недопустимый или повторяющийся файл")
		}
		seen[asset.Filename] = true
		if asset.SHA256 != "" {
			if len(asset.SHA256) != 64 {
				return errors.New("манифест содержит неверную контрольную сумму")
			}
			if _, err := hex.DecodeString(asset.SHA256); err != nil {
				return errors.New("манифест содержит неверную контрольную сумму")
			}
		}
		file, err := openArchiveRegular(base, "media/"+asset.Filename)
		if err != nil {
			return fmt.Errorf("файл архива отсутствует или небезопасен: %q", asset.Filename)
		}
		info, err := file.Stat()
		closeErr := file.Close()
		if err != nil || closeErr != nil || info.Size() > maxArchiveMediaSize ||
			((asset.Size > 0 || asset.SHA256 != "") && asset.Size != info.Size()) {
			return fmt.Errorf("размер файла архива не соответствует манифесту: %q", asset.Filename)
		}
	}
	return nil
}
