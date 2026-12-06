package server

/*
#include <libproc.h>
#include <mach/message.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#include <sys/param.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>

static int peer_token(int fd, audit_token_t *token) {
	socklen_t size = sizeof(*token);
	return getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, token, &size) == 0 && size == sizeof(*token);
}

// Darwin's audit token layout stores effective UID at slot 1 and PID at slot 5.
static int peer_identity(int fd, uid_t *uid, audit_token_t *token) {
	gid_t gid;
	return getpeereid(fd, uid, &gid) == 0 && peer_token(fd, token) && token->val[1] == *uid;
}

// PROC_PIDUNIQIDENTIFIERINFO is a stable XNU ABI, not exposed by every SDK.
// See bsd/sys/proc_info_private.h: proc_uniqidentifierinfo.
#ifndef PROC_PIDUNIQIDENTIFIERINFO
#define PROC_PIDUNIQIDENTIFIERINFO 17
#endif
struct pid_identity {
	uint8_t prefix[32];
	int32_t version;
	uint8_t suffix[20];
};
_Static_assert(offsetof(struct pid_identity, version) == 32, "unexpected PID version offset");
_Static_assert(sizeof(struct pid_identity) == 56, "unexpected process identity size");

static int pid_version_matches(pid_t pid, uint32_t version) {
	struct pid_identity info;
	return proc_pidinfo(pid, PROC_PIDUNIQIDENTIFIERINFO, 0, &info, sizeof(info)) == sizeof(info) &&
		(uint32_t)info.version == version;
}

static int peer_working_directory(int fd, const audit_token_t *accepted, char *path) {
	audit_token_t before, after;
	struct proc_vnodepathinfo info;
	struct stat cwd;
	if (!peer_token(fd, &before) || memcmp(accepted, &before, sizeof(before)) != 0) {
		return 0;
	}
	pid_t pid = (pid_t)before.val[5];
	uint32_t version = before.val[7];
	if (pid <= 0 || !pid_version_matches(pid, version) ||
		proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &info, sizeof(info)) != sizeof(info) ||
		!pid_version_matches(pid, version)) {
		return 0;
	}
	const struct vnode_info_path *dir = &info.pvi_cdir;
	if (dir->vip_path[0] != '/' || dir->vip_path[sizeof(dir->vip_path) - 1] != '\0' ||
		lstat(dir->vip_path, &cwd) != 0 || !S_ISDIR(cwd.st_mode) ||
		(uint32_t)cwd.st_dev != dir->vip_vi.vi_stat.vst_dev || cwd.st_ino != dir->vip_vi.vi_stat.vst_ino ||
		!peer_token(fd, &after) || memcmp(&before, &after, sizeof(after)) != 0) {
		return 0;
	}
	memcpy(path, dir->vip_path, sizeof(dir->vip_path));
	return 1;
}
*/
import "C"

import "net"

func peerOf(c net.Conn) peer {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return peer{}
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return peer{}
	}
	var uid C.uid_t
	var token C.audit_token_t
	var verified bool
	if err := raw.Control(func(fd uintptr) {
		verified = C.peer_identity(C.int(fd), &uid, &token) == 1
	}); err != nil || !verified {
		return peer{}
	}
	return peer{uid: int(uid), cwd: func() string {
		var path [C.MAXPATHLEN]C.char
		var ok bool
		if err := raw.Control(func(fd uintptr) {
			ok = C.peer_working_directory(C.int(fd), &token, &path[0]) == 1
		}); err != nil || !ok {
			return ""
		}
		return C.GoString(&path[0])
	}}
}
