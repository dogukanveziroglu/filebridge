#!/usr/bin/env bash
# Installs what the tests need on a Linux computer of the CI: vaults and servers.
#
#	scripts/ci-packages.sh FOLDER          for all tests
#	scripts/ci-packages.sh FOLDER servers  also Apache and two FTP servers, which the tests run without root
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

if [ ! -e "$folder/complete" ]; then
	as_root apt-get update
	get "$folder/all" dbus-daemon gnome-keyring openssh-server samba
	if [ "${2:-}" = servers ]; then
		get "$folder/servers" apache2-bin vsftpd
		get "$folder/proftpd" proftpd-core proftpd-mod-crypto # they exclude vsftpd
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
fi
