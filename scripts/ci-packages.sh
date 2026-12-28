#!/usr/bin/env bash
# Installs what the tests need on a Linux computer of the CI: vaults, servers and what mounts a folder.
#
#	scripts/ci-packages.sh FOLDER          for all tests
#	scripts/ci-packages.sh FOLDER servers  also Apache, two FTP servers and two object stores, which the tests run without root
#
# The workflow keeps FOLDER between the runs, one for each of the two, for as long as the image of the runner is
# the same. The servers of Ubuntu are very slow now and then: 19 MB have taken more than three minutes, and
# everybody waits for the last job.
set -euo pipefail
folder=$1

# as_root asks nobody anything.
as_root() { sudo DEBIAN_FRONTEND=noninteractive "$@"; }

# get FOLDER PACKAGE... downloads packages and what they need and is not there yet.
get() {
	mkdir -p "$1/partial"
	as_root apt-get install --yes --no-install-recommends --download-only -o Dir::Cache::archives="$1" "${@:2}"
}

# The object stores are in no package of Ubuntu, so they come from their releases, each with its checksum. Versity is
# maintained and keeps conditions. MinIO is not maintained any more, but many people have it, and it ignores some conditions.
releases=https://github.com
versity=versity/versitygw/releases/download/v1.12.0/versitygw_v1.12.0_Linux_x86_64.tar.gz
minio=minio/minio/releases/download/RELEASE.2025-09-07T16-13-09Z/minio.linux-amd64.RELEASE.2025-09-07T16-13-09Z
checksums="\
15b44981a0e50e3c96eaa44c416b396a12122fe3f625e71f2db1c26cf36d508e  versitygw.tar.gz
7c5bd8512c6e966455b1d198209358b2d191c77a83ab377c4073281065fb855f  minio"

if [ ! -e "$folder/complete" ]; then
	as_root apt-get update
	get "$folder/all" dbus-daemon fuse3 gnome-keyring openssh-server samba
	if [ "${2:-}" = servers ]; then
		get "$folder/servers" apache2-bin vsftpd
		get "$folder/proftpd" proftpd-core proftpd-mod-crypto # they exclude vsftpd
		mkdir -p "$folder/stores"
		curl -fsSL --fail-early --retry 5 --max-time 300 -o "$folder/stores/versitygw.tar.gz" "$releases/$versity" -o "$folder/stores/minio" "$releases/$minio"
	fi
	sudo chown -R "$(id -u)" "$folder"
	touch "$folder/complete"
fi

# Nobody can answer a question about a file that the image has changed, such as one of sshd.
as_root dpkg --force-confold --install "$folder"/all/*.deb
if [ "${2:-}" = servers ]; then
	# AppArmor lets ProFTPD at its own place read nothing of the tests.
	as_root dpkg --install "$folder"/servers/*.deb
	sudo cp /usr/sbin/vsftpd /usr/local/sbin/vsftpd
	as_root dpkg --remove vsftpd
	as_root dpkg --install "$folder"/proftpd/*.deb
	sudo cp /usr/sbin/proftpd /usr/local/sbin/proftpd
	sudo ln -s /usr/lib/proftpd /usr/local/lib/proftpd
	(cd "$folder/stores" && echo "$checksums" | sha256sum --check --strict)
	sudo tar -xzf "$folder/stores/versitygw.tar.gz" --no-same-owner --strip-components=1 -C /usr/local/bin versitygw_v1.12.0_Linux_x86_64/versitygw
	sudo install "$folder/stores/minio" /usr/local/bin/minio
fi
