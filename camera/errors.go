package camera

import "errors"

// Errors of [Snapshot] beside those of package bambu. Test for them with
// errors.Is.
var (
	// ErrRefused reports that the port 6000 camera hung up, which is all it
	// does about a wrong access code or a disabled camera, so it is not
	// bambu.ErrAccessCode.
	ErrRefused = errors.New("bambu: printer hung up; wrong access code or camera disabled")
	// ErrNoPicture reports that the camera delivered no usable picture.
	ErrNoPicture = errors.New("bambu: no usable picture")
	// ErrFFmpegMissing reports that the camera needs ffmpeg and it was not found.
	ErrFFmpegMissing = errors.New("bambu: ffmpeg is needed for this printer's camera and was not found")
)
