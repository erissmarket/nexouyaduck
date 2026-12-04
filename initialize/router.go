package initialize

import (
	"nexouyaduck/internal/duckgo"
	"nexouyaduck/middlewares"
	"os"

	"github.com/gin-gonic/gin"
)

func RegisterRouter() *gin.Engine {
	handler := NewHandle(
		checkProxy(),
	)

	router := gin.Default()
	router.Use(middlewares.Cors)

	router.GET("/", func(c *gin.Context) {
		c.JSON(200, gin.H{
			"message":       "DuckAI2API God-Edition is running!",
			"warm_sessions": duckgo.GlobalSessionPool.Size(),
			"active_proxies": handler.proxy.ActiveCount(),
		})
	})

	router.GET("/ping", func(c *gin.Context) {
		c.JSON(200, gin.H{
			"message": "pong",
		})
	})

	// Generated-image download: /images/:id[.ext]?size=512x512&format=jpeg&download=1&name=myimage
	router.GET("/images/:id", serveStoredImage)
	router.HEAD("/images/:id", serveStoredImage)

	// Rotating proxy pool + VQD session pool status / manual refresh
	router.GET("/v1/proxy/status", func(c *gin.Context) {
		if SubProxyManager == nil {
			c.JSON(200, gin.H{
				"enabled":         false,
				"healthy_proxies": 0,
				"warm_sessions":   duckgo.GlobalSessionPool.Size(),
			})
			return
		}
		st := SubProxyManager.Status()
		c.JSON(200, gin.H{
			"enabled":                st.Enabled,
			"core":                   st.Core,
			"healthy_proxies":        st.Healthy,
			"direct_healthy_proxies": st.DirectHealthy,
			"total_active_proxies":   handler.proxy.ActiveCount(),
			"warm_vqd_sessions":      duckgo.GlobalSessionPool.Size(),
			"spare_nodes":            st.Spares,
			"sub_sources":            st.SubURLs,
			"last_fetch":             st.LastFetch,
			"fetch_error":            st.FetchError,
			"proxies":                st.Proxies,
			"direct_proxies":         st.DirectProxies,
		})
	})
	router.POST("/v1/proxy/refresh", func(c *gin.Context) {
		if SubProxyManager == nil {
			c.JSON(503, gin.H{"error": "subproxy disabled"})
			return
		}
		SubProxyManager.ForceRefresh()
		c.JSON(200, gin.H{"message": "refresh triggered (sing-box + direct harvester)"})
	})

	prefixGroup := os.Getenv("PREFIX")
	if prefixGroup != "" {
		prefixRouter := router.Group(prefixGroup)
		{
			registerRoutes(prefixRouter, handler)
		}
	}

	registerRoutes(&router.RouterGroup, handler)
	return router
}

func registerRoutes(group *gin.RouterGroup, handler *Handler) {
	// Chat completions
	group.OPTIONS("/v1/chat/completions", optionsHandler)
	group.POST("/v1/chat/completions", middlewares.Authorization, handler.duckduckgo)

	// Anthropic Messages API (Claude Code native protocol)
	group.OPTIONS("/v1/messages", optionsHandler)
	group.POST("/v1/messages", middlewares.Authorization, handler.messagesHandler)

	// Responses API
	group.OPTIONS("/v1/responses", optionsHandler)
	group.POST("/v1/responses", middlewares.Authorization, handler.responses)

	// Images
	group.OPTIONS("/v1/images/generations", optionsHandler)
	group.OPTIONS("/v1/images/edits", optionsHandler)
	group.POST("/v1/images/generations", middlewares.Authorization, handler.imageGenerations)
	group.POST("/v1/images/edits", middlewares.Authorization, handler.imageEdits)

	// Files
	group.OPTIONS("/v1/files", optionsHandler)
	group.POST("/v1/files", middlewares.Authorization, handler.filesUpload)
	group.GET("/v1/files", middlewares.Authorization, handler.filesList)
	group.GET("/v1/files/:file_id", middlewares.Authorization, handler.filesGet)
	group.DELETE("/v1/files/:file_id", middlewares.Authorization, handler.filesDelete)
	group.GET("/v1/files/:file_id/content", middlewares.Authorization, handler.filesContent)

	// Audio
	group.OPTIONS("/v1/audio/transcriptions", optionsHandler)
	group.POST("/v1/audio/transcriptions", middlewares.Authorization, handler.audioTranscriptions)
	group.OPTIONS("/v1/audio/speech", optionsHandler)
	group.POST("/v1/audio/speech", middlewares.Authorization, handler.audioSpeech)

	// Models
	group.OPTIONS("/v1/models", optionsHandler)
	group.GET("/v1/models", middlewares.Authorization, handler.engines)
}
