package main

import "github.com/dogukanveziroglu/filebridge/internal/rcl"

// toEngine and toDisk change how names on this computer are written. The engine writes them
// as rclone does: a symbol stands for each control character, such as ␊ for a line break, and
// a quote sign (‛) comes before a real symbol, before a real ／ and before another quote sign.
// Without the change, a name with a line break could not be given, and one with a symbol would
// mean another file.
var toEngine, toDisk = rcl.PathFromDisk, rcl.PathToDisk
