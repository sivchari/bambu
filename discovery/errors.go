package discovery

import "errors"

// ErrPortInUse reports a discovery port held exclusively by another program,
// usually Bambu Studio.
var ErrPortInUse = errors.New("bambu: another program holds the UDP port, often Bambu Studio")
