/*
Package images provides small, pure helpers for validating, encoding, and thumbnailing images.
It takes bytes/io.Reader in and gives bytes out; it has no knowledge of HTTP or object storage.

Supported formats are PNG, JPEG, and GIF. Thumbnailing preserves aspect ratio and never upscales.

Orientation: JPEG thumbnails honor the EXIF Orientation tag, so a photo captured in portrait on a
phone (which stores landscape pixels plus an orientation flag) thumbnails upright. Orientation is
read only from JPEG data; PNG and GIF have no equivalent tag.

Animation: animated GIFs keep their animation — every frame is resized and re-quantized, and the
loop count and per-frame delays are preserved. Single-frame GIFs stay single-frame.
Frames are processed one at a time, so memory does not grow with the length of the animation beyond
the encoded result.

Limits: a small file can declare a great many pixels, so Decode and Thumbnail read an image's size
and frame count from its headers and return ErrImageTooLarge, before decoding any pixels, for one
over the limits. The defaults are 50 megapixels per image, 300 frames, and 200 megapixels across all
frames; WithMaxPixels, WithMaxFrames and WithMaxTotalPixels change them.
*/
package images
