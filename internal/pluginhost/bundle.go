package pluginhost

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"relaybot/internal/domain"
)

const (
	maxUploadBytes      = 128 << 20
	maxBundleTotalBytes = 256 << 20
	maxBundleFileBytes  = 100 << 20
	maxBundleEntries    = 2048
	maxManifestBytes    = 256 << 10
	maxBundlePathLength = 1024
	maxBundlePathSeg    = 255
)

// bundle is a fully validated plugin directory staged on disk.
type bundle struct {
	manifest      domain.PluginManifest
	manifestJSON  []byte
	executableRel string
	executable    string
	sha256        string
	kind          string
}

type zipEntry struct {
	file *zip.File
	rel  string
	dir  bool
}

func extractBundle(dst string, archive *zip.Reader, expectID string) (bundle, error) {
	if len(archive.File) > maxBundleEntries {
		return bundle{}, fmt.Errorf("zip 条目过多（最多 %d 个）", maxBundleEntries)
	}
	entries := make([]zipEntry, 0, len(archive.File))
	names := make([]string, len(archive.File))
	seen := make(map[string]bool, len(archive.File))
	for index, file := range archive.File {
		dir := strings.HasSuffix(file.Name, "/") || file.FileInfo().IsDir()
		raw := strings.TrimSuffix(file.Name, "/")
		name, err := safeZipEntryName(raw)
		if err != nil {
			return bundle{}, fmt.Errorf("zip 条目 %q 不安全：%w", file.Name, err)
		}
		key := strings.ToLower(name)
		if seen[key] {
			return bundle{}, fmt.Errorf("zip 条目重复：%q", name)
		}
		seen[key] = true
		names[index] = name
		entries = append(entries, zipEntry{file: file, rel: name, dir: dir})
	}

	prefix := ""
	if !seen["plugin.json"] {
		for _, name := range names {
			if !strings.HasSuffix(name, "/plugin.json") {
				continue
			}
			candidate := strings.TrimSuffix(name, "/plugin.json")
			if !strings.Contains(candidate, "/") {
				if prefix != "" && prefix != candidate {
					return bundle{}, errors.New("zip 内存在多个 plugin.json")
				}
				prefix = candidate
			}
		}
		if prefix == "" {
			return bundle{}, errors.New("zip 根目录缺少 plugin.json")
		}
		prefix += "/"
		for _, name := range names {
			if name == strings.TrimSuffix(prefix, "/") {
				continue
			}
			if !strings.HasPrefix(name, prefix) {
				return bundle{}, fmt.Errorf("zip 条目 %q 不在插件目录 %q 内", name, prefix)
			}
		}
		for index := range entries {
			entries[index].rel = strings.TrimPrefix(entries[index].rel, prefix)
			if entries[index].rel == "" {
				entries[index].rel = "."
				entries[index].dir = true
			}
		}
	}

	if err := os.MkdirAll(dst, 0o700); err != nil {
		return bundle{}, err
	}
	remaining := int64(maxBundleTotalBytes)
	for _, entry := range entries {
		if entry.dir {
			continue
		}
		file := entry.file
		if file.Flags&0x1 != 0 {
			return bundle{}, fmt.Errorf("zip 条目 %q 已加密", file.Name)
		}
		if file.Method != zip.Store && file.Method != zip.Deflate {
			return bundle{}, fmt.Errorf("zip 条目 %q 使用了不支持的压缩方式", file.Name)
		}
		mode := file.Mode()
		if mode&os.ModeSymlink != 0 {
			return bundle{}, fmt.Errorf("zip 条目 %q 是符号链接", file.Name)
		}
		if mode&os.ModeType != 0 {
			return bundle{}, fmt.Errorf("zip 条目 %q 不是普通文件", file.Name)
		}
		if file.UncompressedSize64 > maxBundleFileBytes {
			return bundle{}, fmt.Errorf("zip 条目 %q 过大", file.Name)
		}
		reader, err := file.Open()
		if err != nil {
			return bundle{}, err
		}
		written, err := writeBundleFile(dst, entry.rel, reader, &remaining)
		_ = reader.Close()
		if err != nil {
			return bundle{}, err
		}
		if written == 0 && file.UncompressedSize64 > 0 {
			return bundle{}, fmt.Errorf("zip 条目 %q 没有数据", file.Name)
		}
	}

	manifest, raw, err := loadManifestFile(dst)
	if err != nil {
		return bundle{}, err
	}
	if !domain.ValidPluginID(manifest.ID) {
		return bundle{}, fmt.Errorf("插件 ID 无效：%q", manifest.ID)
	}
	if expectID != "" && manifest.ID != expectID {
		return bundle{}, fmt.Errorf("zip 内插件 ID 为 %q，与目标 %q 不一致", manifest.ID, expectID)
	}
	rel, err := validateExecutablePath(manifest.Executable)
	if err != nil {
		return bundle{}, err
	}
	executable, err := safeJoin(dst, rel)
	if err != nil {
		return bundle{}, err
	}
	hash, err := verifyExecutable(executable)
	if err != nil {
		return bundle{}, err
	}
	if manifest.SHA256 != "" && !strings.EqualFold(manifest.SHA256, hash) {
		return bundle{}, fmt.Errorf("plugin.json 声明的 sha256 与实际文件不一致")
	}
	updated, err := setManifestSHA(raw, hash)
	if err != nil {
		return bundle{}, err
	}
	if err := writeFile0600(filepath.Join(dst, "plugin.json"), updated); err != nil {
		return bundle{}, err
	}
	manifest.SHA256 = hash
	return bundle{
		manifest: manifest, manifestJSON: updated, executableRel: rel,
		executable: executable, sha256: hash, kind: "zip",
	}, nil
}

// stageFromExecutable copies the current install directory and replaces only
// the manifest's executable with the uploaded bytes.
func stageFromExecutable(dst, sourceDir string, source io.Reader, size int64) (bundle, error) {
	if size > maxBundleFileBytes {
		return bundle{}, fmt.Errorf("可执行文件过大（最多 %d MiB）", maxBundleFileBytes>>20)
	}
	if err := copyPluginTree(sourceDir, dst); err != nil {
		return bundle{}, err
	}
	manifest, raw, err := loadManifestFile(dst)
	if err != nil {
		return bundle{}, err
	}
	rel, err := validateExecutablePath(manifest.Executable)
	if err != nil {
		return bundle{}, err
	}
	executable, err := safeJoin(dst, rel)
	if err != nil {
		return bundle{}, err
	}
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		return bundle{}, err
	}
	file, err := os.OpenFile(executable, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return bundle{}, err
	}
	written, copyErr := io.Copy(file, io.LimitReader(source, maxBundleFileBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		return bundle{}, copyErr
	}
	if closeErr != nil {
		return bundle{}, closeErr
	}
	if written == 0 {
		return bundle{}, errors.New("可执行文件为空")
	}
	if written > maxBundleFileBytes {
		return bundle{}, fmt.Errorf("可执行文件过大（最多 %d MiB）", maxBundleFileBytes>>20)
	}
	hash, err := verifyExecutable(executable)
	if err != nil {
		return bundle{}, err
	}
	updated, err := setManifestSHA(raw, hash)
	if err != nil {
		return bundle{}, err
	}
	if err := writeFile0600(filepath.Join(dst, "plugin.json"), updated); err != nil {
		return bundle{}, err
	}
	manifest.SHA256 = hash
	return bundle{
		manifest: manifest, manifestJSON: updated, executableRel: rel,
		executable: executable, sha256: hash, kind: "exe",
	}, nil
}

func writeBundleFile(root, rel string, source io.Reader, remaining *int64) (int64, error) {
	full, err := safeJoin(root, rel)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return 0, err
	}
	file, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	written, copyErr := io.Copy(file, io.LimitReader(source, maxBundleFileBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		return written, copyErr
	}
	if closeErr != nil {
		return written, closeErr
	}
	if written > maxBundleFileBytes {
		return written, fmt.Errorf("zip 条目 %q 解压后过大", rel)
	}
	*remaining -= written
	if *remaining < 0 {
		return written, errors.New("zip 解压后总大小超过限制")
	}
	return written, nil
}

func loadManifestFile(dir string) (domain.PluginManifest, []byte, error) {
	path := filepath.Join(dir, "plugin.json")
	info, err := os.Stat(path)
	if err != nil {
		return domain.PluginManifest{}, nil, fmt.Errorf("读取 plugin.json 失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 不是普通文件")
	}
	if info.Size() > maxManifestBytes {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 过大")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.PluginManifest{}, nil, err
	}
	var manifest domain.PluginManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return domain.PluginManifest{}, nil, fmt.Errorf("解析 plugin.json 失败：%w", err)
	}
	if strings.TrimSpace(manifest.ID) == "" {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 缺少 id")
	}
	if strings.TrimSpace(manifest.Name) == "" {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 缺少 name")
	}
	if strings.TrimSpace(manifest.Version) == "" {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 缺少 version")
	}
	if strings.TrimSpace(manifest.Executable) == "" {
		return domain.PluginManifest{}, nil, errors.New("plugin.json 缺少 executable")
	}
	if err := validateConsoleManifest(manifest); err != nil {
		return domain.PluginManifest{}, nil, err
	}
	if err := validateToolGroups(manifest); err != nil {
		return domain.PluginManifest{}, nil, err
	}
	return manifest, raw, nil
}

// validateToolGroups caps the manifest-declared AI tool categories. The host
// renders these titles and "when" hints into the system prompt, so an uploaded
// manifest must not be able to inject unbounded text or a huge command list.
func validateToolGroups(manifest domain.PluginManifest) error {
	if len(manifest.ToolGroups) > 20 {
		return errors.New("plugin.json tool_groups 不能超过 20 组")
	}
	commands := 0
	for index, group := range manifest.ToolGroups {
		if strings.TrimSpace(group.Title) == "" {
			return fmt.Errorf("plugin.json tool_groups[%d] 缺少 title", index)
		}
		if len([]rune(group.Title)) > 60 {
			return fmt.Errorf("plugin.json tool_groups[%d] title 过长", index)
		}
		if len([]rune(group.ID)) > 60 {
			return fmt.Errorf("plugin.json tool_groups[%d] id 过长", index)
		}
		if len([]rune(group.Description)) > 300 || len([]rune(group.When)) > 300 {
			return fmt.Errorf("plugin.json tool_groups[%d] description/when 过长", index)
		}
		// These strings are rendered into the model's system prompt as category
		// labels. Newlines or control characters would let a manifest forge
		// extra prompt lines, so reject them instead of escaping later.
		for _, value := range append([]string{group.Title, group.Description, group.When}, group.Keywords...) {
			if unsafePromptText(value) {
				return fmt.Errorf("plugin.json tool_groups[%d] 含有换行或控制字符", index)
			}
		}
		if len(group.Keywords) > 10 {
			return fmt.Errorf("plugin.json tool_groups[%d] keywords 过多", index)
		}
		for _, keyword := range group.Keywords {
			if len([]rune(keyword)) > 40 {
				return fmt.Errorf("plugin.json tool_groups[%d] keyword 过长", index)
			}
		}
		commands += len(group.Commands)
		if commands > 200 {
			return errors.New("plugin.json tool_groups 命令总数过多")
		}
		for _, path := range group.Commands {
			if len(path) == 0 || len(path) > 8 {
				return fmt.Errorf("plugin.json tool_groups[%d] 命令路径长度不合法", index)
			}
			for _, step := range path {
				if strings.TrimSpace(step) == "" {
					return fmt.Errorf("plugin.json tool_groups[%d] 命令路径包含空节点", index)
				}
				if unsafePromptText(step) {
					return fmt.Errorf("plugin.json tool_groups[%d] 命令路径含有控制字符", index)
				}
			}
		}
	}
	return nil
}

// unsafePromptText reports characters that could break the host-rendered
// catalog line structure or hide content from a human reviewer.
func unsafePromptText(value string) bool {
	for _, character := range value {
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) {
			return true
		}
		switch character {
		case ' ', ' ':
			return true
		}
	}
	return false
}

// validateConsoleManifest enforces the self-rendered console contract. A
// plugin may only declare a console it can actually serve, so the admin
// capability must be present.
func validateConsoleManifest(manifest domain.PluginManifest) error {
	if manifest.Console == nil {
		return nil
	}
	if mode := strings.ToLower(strings.TrimSpace(manifest.Console.Mode)); mode != "html" {
		return fmt.Errorf("plugin.json console.mode 不支持：%q", manifest.Console.Mode)
	}
	if len([]rune(manifest.Console.Title)) > 120 {
		return errors.New("plugin.json console.title 过长")
	}
	for _, name := range manifest.Capabilities {
		if strings.EqualFold(strings.TrimSpace(name), domain.CapabilityAdmin) {
			return nil
		}
	}
	return errors.New("plugin.json 声明 console 时必须包含 " + domain.CapabilityAdmin + " 能力")
}

func verifyExecutable(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("插件可执行文件不存在：%w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("插件可执行文件不是普通文件")
	}
	if info.Size() > maxBundleFileBytes {
		return "", fmt.Errorf("可执行文件过大（最多 %d MiB）", maxBundleFileBytes>>20)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	header := make([]byte, 4)
	if _, err := io.ReadFull(file, header); err != nil {
		return "", errors.New("可执行文件为空或无法读取")
	}
	if err := checkExecutableHeader(header); err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// checkExecutableHeader accepts the native executable format of the host OS.
// Uploads are built for the machine that will run them, so a Mac host must
// accept Mach-O, a Linux host ELF, and Windows PE. The check is a format sniff,
// not a security boundary: the host still hashes and pins the file.
func checkExecutableHeader(header []byte) error {
	switch runtime.GOOS {
	case "windows":
		if header[0] == 'M' && header[1] == 'Z' {
			return nil
		}
		return errors.New("可执行文件不是 Windows PE 程序")
	case "linux":
		if header[0] == 0x7f && header[1] == 'E' && header[2] == 'L' && header[3] == 'F' {
			return nil
		}
		return errors.New("可执行文件不是 Linux ELF 程序")
	case "darwin":
		machO := [][4]byte{
			{0xfe, 0xed, 0xfa, 0xce}, {0xce, 0xfa, 0xed, 0xfe},
			{0xfe, 0xed, 0xfa, 0xcf}, {0xcf, 0xfa, 0xed, 0xfe},
			{0xca, 0xfe, 0xba, 0xbe}, {0xbe, 0xba, 0xfe, 0xca},
		}
		for _, magic := range machO {
			if header[0] == magic[0] && header[1] == magic[1] &&
				header[2] == magic[2] && header[3] == magic[3] {
				return nil
			}
		}
		return errors.New("可执行文件不是 macOS Mach-O 程序")
	default:
		return nil
	}
}

func copyPluginTree(sourceDir, dst string) error {
	info, err := os.Stat(sourceDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("插件安装目录不可用：%w", err)
	}
	total := int64(0)
	return filepath.WalkDir(sourceDir, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(sourceDir, current)
		if err != nil {
			return err
		}
		if relative == "." {
			return os.MkdirAll(dst, 0o700)
		}
		name := entry.Name()
		if entry.IsDir() {
			switch name {
			case "data", "run", "override", ".tmp":
				return fs.SkipDir
			}
			if strings.HasPrefix(name, "stage-") || strings.HasPrefix(name, "override.") {
				return fs.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, relative), 0o700)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if info.Size() > maxBundleFileBytes || total > maxBundleTotalBytes {
			return errors.New("插件目录超过大小限制")
		}
		source, err := os.Open(current)
		if err != nil {
			return err
		}
		target, err := os.OpenFile(filepath.Join(dst, relative), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			_ = source.Close()
			return err
		}
		_, copyErr := io.Copy(target, source)
		closeErr := target.Close()
		sourceErr := source.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		return sourceErr
	})
}

func safeZipEntryName(name string) (string, error) {
	if name == "" {
		return "", errors.New("路径为空")
	}
	if strings.ContainsRune(name, 0) {
		return "", errors.New("路径包含空字符")
	}
	if strings.Contains(name, "\\") {
		return "", errors.New("路径包含反斜杠")
	}
	if strings.HasPrefix(name, "/") || path.IsAbs(name) {
		return "", errors.New("路径为绝对路径")
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", errors.New("路径包含盘符")
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", errors.New("路径包含上级目录")
	}
	if len(cleaned) > maxBundlePathLength {
		return "", errors.New("路径过长")
	}
	for _, segment := range strings.Split(cleaned, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", errors.New("路径包含空目录段")
		}
		if len(segment) > maxBundlePathSeg {
			return "", errors.New("路径段过长")
		}
		if strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") {
			return "", errors.New("路径段以点或空格结尾")
		}
		for _, character := range segment {
			if character < 0x20 {
				return "", errors.New("路径包含控制字符")
			}
		}
		if windowsReservedName(segment) {
			return "", errors.New("路径使用了 Windows 保留名称")
		}
	}
	return cleaned, nil
}

func validateExecutablePath(name string) (string, error) {
	cleaned, err := safeZipEntryName(strings.TrimSpace(name))
	if err != nil {
		return "", fmt.Errorf("executable 路径不安全：%w", err)
	}
	return cleaned, nil
}

func windowsReservedName(segment string) bool {
	base := strings.ToUpper(segment)
	if index := strings.IndexByte(base, '.'); index >= 0 {
		base = base[:index]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		return base[3] >= '1' && base[3] <= '9'
	}
	return false
}

func setManifestSHA(raw []byte, hash string) ([]byte, error) {
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("解析 plugin.json 失败：%w", err)
	}
	encoded, err := json.Marshal(hash)
	if err != nil {
		return nil, err
	}
	value["sha256"] = encoded
	updated, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(updated, '\n'), nil
}

func writeFile0600(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
