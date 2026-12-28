// Package lookup holds the argument that keeps oauth2server.Store's
// GetAccessToken to the server.
//
// It is internal so that its constructor is: oauth2server aliases the type for
// implementations in other modules to name, and nothing outside oauth2server's
// own tree can build one that carries a hash.
package lookup

// AccessToken names the access token a server is asking its store about. See
// oauth2server.AccessTokenLookup.
type AccessToken struct {
	hash string
}

// NewAccessToken names the access token stored under hash.
func NewAccessToken(hash string) AccessToken {
	return AccessToken{hash: hash}
}

// Hash returns the digest the token is stored under. It is empty for the zero
// value, which a store refuses.
func (l AccessToken) Hash() string {
	return l.hash
}
