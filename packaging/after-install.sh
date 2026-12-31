#!/bin/sh
# DEB calls this with "configure" and the version from before, RPM with the number of versions that are there now.
# It starts and stops nothing: the engines belong to the users of this computer.
# DEB also calls it like that when filebridge was removed before, and not only updated.
case "$1:$2" in
configure:?* | [2-9]:*)
	( # what cannot be printed is no reason to stop an installation in the middle
		echo "If an engine of filebridge runs here, it goes on with the version from before. Each user begins with"
		echo "this one like this, after closing what programs have open in folders of filebridge:"
		echo "  filebridge engine stop && filebridge engine start"
	) || true
	;;
esac
