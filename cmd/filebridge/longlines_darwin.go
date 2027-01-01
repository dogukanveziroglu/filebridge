package main

import "golang.org/x/sys/unix"

// setAndForget is setTermios that also forgets what was typed and nobody has read.
const getTermios, setTermios, setAndForget = unix.TIOCGETA, unix.TIOCSETA, unix.TIOCSETAF
