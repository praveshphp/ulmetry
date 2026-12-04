package procfs

import "bytes"

// Mount is one filesystem from /proc/self/mounts.
type Mount struct {
	Device     string
	MountPoint string
	FSType     string
}

// localFSTypes are disk-backed filesystems worth reporting. Network
// filesystems (nfs, cifs, 9p) are left out on purpose: statfs on a dead
// network mount can block for minutes.
var localFSTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true,
	"zfs": true, "f2fs": true, "jfs": true, "reiserfs": true, "vfat": true,
	"exfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true,
}

// ParseMounts parses /proc/self/mounts and returns the local disk-backed
// filesystems. When one device is mounted several times (bind mounts, btrfs
// subvolumes) only the first mount point is kept, so its space is not
// counted twice. Read-only mounts are skipped: they always look 100% full
// (e.g. WSL's kernel-headers image, snap squashfs) but can never fill up.
func ParseMounts(data []byte) ([]Mount, error) {
	var out []Mount
	seen := make(map[string]bool)
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		dev, rest := nextField(line)
		mnt, rest := nextField(rest)
		fstype, rest := nextField(rest)
		opts, _ := nextField(rest)
		if len(fstype) == 0 {
			continue
		}
		if !localFSTypes[string(fstype)] { // no allocation: map lookup by string(b)
			continue
		}
		if isReadOnly(opts) {
			continue
		}
		device := unescapeOctal(dev)
		if seen[device] {
			continue
		}
		seen[device] = true
		out = append(out, Mount{Device: device, MountPoint: unescapeOctal(mnt), FSType: string(fstype)})
	}
	return out, nil
}

// unescapeOctal decodes the kernel's escaping of spaces and other special
// characters in mount fields: "\040" is a space, "\134" a backslash.
func unescapeOctal(b []byte) string {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+3 < len(b) && isOctal(b[i+1]) && isOctal(b[i+2]) && isOctal(b[i+3]) {
			out = append(out, (b[i+1]-'0')<<6|(b[i+2]-'0')<<3|(b[i+3]-'0'))
			i += 3
			continue
		}
		out = append(out, b[i])
	}
	return string(out)
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// isReadOnly reports whether a mount options field ("ro,relatime") has "ro".
func isReadOnly(opts []byte) bool {
	for len(opts) > 0 {
		var opt []byte
		if i := bytes.IndexByte(opts, ','); i >= 0 {
			opt, opts = opts[:i], opts[i+1:]
		} else {
			opt, opts = opts, nil
		}
		if string(opt) == "ro" {
			return true
		}
	}
	return false
}
