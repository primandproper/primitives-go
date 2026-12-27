/*
Package qrcodes provides QR code generation for TOTP two-factor authentication setup.

A Builder returns the QR code as a PNG data URI, and the otpauth:// URI inside it
for a page that also offers manual entry.

# Upgrading from v2

Builder gained OTPAuthURI, so an implementation of it outside this module needs
that method.
*/
package qrcodes
