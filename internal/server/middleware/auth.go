package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"

	"github.com/gin-gonic/gin"
)

func AuthRequired(secret string) gin.HandlerFunc {
	// Tokens are compared as SHA-256 digests in constant time, so response timing
	// reveals neither the secret's content nor its length.
	want := sha256.Sum256([]byte(secret))
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		splittedHeader := strings.Split(authHeader, " ")

		if len(splittedHeader) != 2 || splittedHeader[0] != "Bearer" {
			c.JSON(401, gin.H{
				"error": "Unable to parse 'Authorization' header",
			})
			c.Abort()
			return
		}

		token := splittedHeader[1]
		if token == "" {
			c.JSON(401, gin.H{"error": "Authorization token required"})
			c.Abort()
			return
		} else if got := sha256.Sum256([]byte(token)); subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			c.JSON(403, gin.H{"error": "Invalid token provided"})
			c.Abort()
			return
		}

		c.Next()
	}
}
