package router

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	httpware "github.com/Bengo-Hub/httpware"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	ratelimit "github.com/Bengo-Hub/shared-ratelimit"
	handlers "github.com/bengobox/notifications-api/internal/http/handlers"
	identityhandler "github.com/bengobox/notifications-api/internal/http/handlers/identity"
	devauth "github.com/bengobox/notifications-api/internal/http/middleware"
	"github.com/bengobox/notifications-api/internal/modules/identity"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
)

func New(log *zap.Logger, health *handlers.HealthHandler, notifications *handlers.NotificationHandler, templates *handlers.TemplateHandler, platformProviders *handlers.PlatformProviders, tenantProviders *handlers.TenantProviders, analytics *handlers.AnalyticsHandler, settings *handlers.SettingsHandler, rbacHandler *handlers.RBACHandler, authMeHandler *handlers.AuthMeHandler, deviceTokens *handlers.DeviceTokenHandler, apiKey string, authMiddleware *authclient.AuthMiddleware, authenticator *identityhandler.Authenticator, allowedOrigins []string, tenantSyncer *tenant.Syncer, rateLimiter *ratelimit.Quota, serviceConfig *handlers.ServiceConfigHandler, encryptionKey *handlers.EncryptionKeyHandler, notificationPrefs *handlers.PreferencesHandler, developerKeyAuth *devauth.DeveloperKeyAuth, swaggerHandler *handlers.SwaggerHandler, webhooks *handlers.WebhookHandler, whatsappEmbeddedSignup *handlers.WhatsAppEmbeddedSignupHandler, whatsappTemplates *handlers.WhatsAppTemplates, whatsappProfile *handlers.WhatsAppProfileHandler, whatsappInbox *handlers.WhatsAppInboxHandler, announcementsH *handlers.AnnouncementHandler, broadcastsH *handlers.BroadcastHandler, mailDelivery *handlers.MailDeliveryHandler, whatsappCosts *handlers.WhatsAppCostsHandler, tenantExport http.Handler, outletView func(http.Handler) http.Handler) http.Handler {
	r := chi.NewRouter()

	// Client IP from the edge's trusted header only (chi's RealIP trusts any forwarded header).
	r.Use(ratelimit.TrustedRealIP)
	r.Use(httpware.RequestID)
	// Logging and Timeout wrap the ResponseWriter in a way that breaks a WebSocket upgrade, and
	// Timeout would cut SSE and the tenant export stream: the shared helper skips them for streams.
	r.Use(httpware.BypassForStreaming(httpware.Logging(log)))
	r.Use(httpware.Recover(log))
	r.Use(httpware.BypassForStreaming(middleware.Timeout(30 * time.Second)))
	// The platform's own apps (apex and every subdomain) are always allowed, on top of the configured origins.
	r.Use(httpware.CORS(httpware.StandardCORS(
		append(append([]string(nil), allowedOrigins...), handlers.PlatformOrigins...))))

	// Swagger UI
	r.Get("/v1/docs/*", swaggerHandler.SwaggerUI)

	// Redirect root path to Swagger documentation
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/v1/docs/", http.StatusMovedPermanently)
	})

	r.Route("/api/v1", func(api chi.Router) {
		// Serve OpenAPI spec (public, no auth required; app-secret-gated internal view)
		api.Get("/openapi.json", swaggerHandler.OpenAPIJSON)
		api.Options("/openapi.json", swaggerHandler.OpenAPIJSON)

		// Health endpoints (public)
		api.Get("/healthz", health.Liveness)
		api.Get("/readyz", health.Readiness)
		api.Get("/metrics", health.Metrics)

		// Provider-initiated webhooks (public — the provider calls these directly, no tenant JWT
		// to attach). Same convention as treasury-api's /webhooks/{provider}/... public callback
		// routes. See handlers.WebhookHandler for AT's SMS delivery-report format and Meta's
		// WhatsApp verification handshake + incoming message/status notification format.
		if webhooks != nil {
			api.Route("/webhooks", func(wh chi.Router) {
				wh.Post("/africastalking/dlr", webhooks.AfricasTalkingDLR)
				wh.Post("/africastalking/inbound", webhooks.AfricasTalkingInbound)
				wh.Get("/whatsapp/meta", webhooks.WhatsAppVerify)
				wh.Post("/whatsapp/meta", webhooks.WhatsAppIncoming)
			})
		}

		// The mail server's delivery events (bounces). Public like the provider webhooks above; the
		// HMAC signature header is the authentication, see handlers.MailDeliveryHandler.
		if mailDelivery != nil {
			api.Post("/webhooks/stalwart/delivery", mailDelivery.Webhook)
		}

		// Templates — reading is public (platform-wide resource). Writing and test sends were public
		// too: anyone could overwrite the email every tenant sends, or send real messages (and
		// spend credits) through any tenant's providers. Both now require a signed-in user:
		// editing a template is platform super admin only; a test send needs the send permission
		// and is pinned to the caller's own tenant unless they are a platform admin (TestSend).
		api.Route("/templates", func(tmpl chi.Router) {
			tmpl.Get("/", templates.List)
			tmpl.Get("/*", templates.Get)
			tmpl.Group(func(write chi.Router) {
				if authMiddleware != nil {
					write.Use(authMiddleware.RequireAuth)
				}
				if authenticator != nil {
					write.Use(authenticator.RequireAuth)
				}
				write.Use(tenantContext())
				write.With(func(next http.Handler) http.Handler {
					if authenticator == nil {
						return next
					}
					return authenticator.RequirePermissions(identity.PermNotificationsSend)(next)
				}).Post("/*", templates.TestSend) // handles /*/test
				write.With(func(next http.Handler) http.Handler {
					if authenticator == nil {
						return next
					}
					return authenticator.RequireRoles(identity.RoleSuperAdmin)(next)
				}).Put("/*", templates.Update)
			})
		})

		// Web push browser config (public Firebase client values), resolved centrally so every app
		// registers devices against the right Firebase project without its own build settings.
		if deviceTokens != nil {
			api.Get("/push/web-config", deviceTokens.WebConfig)
		}

		// Platform "what's new" banners for an app's dashboard: public and cached (no secrets, and
		// PIN-terminal sessions must read them too). Writes are platform admin only, below.
		if announcementsH != nil {
			api.Get("/announcements/active", announcementsH.Active)
		}

		// Unsubscribe links in marketing messages: public (no login), signed tokens, one-click POST.
		if broadcastsH != nil {
			broadcastsH.RegisterPublicRoutes(api)
		}

		// Service-to-service routes (INTERNAL_SERVICE_KEY as X-API-Key): MarketFlow campaigns
		// hand their sends to the broadcast engine here.
		if broadcastsH != nil && apiKey != "" {
			api.Group(func(s2s chi.Router) {
				s2s.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if !httpware.ValidServiceKey(r, apiKey) {
							http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
							return
						}
						next.ServeHTTP(w, r)
					})
				})
				s2s.Post("/s2s/broadcasts", broadcastsH.S2SCreate)
			})
		}
		// Template review status by name (service key): MarketFlow sends its mf_*_btn templates
		// from the platform number only once Meta approved them (Sprint 17).
		if whatsappTemplates != nil && apiKey != "" {
			api.Group(func(s2s chi.Router) {
				s2s.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if !httpware.ValidServiceKey(r, apiKey) {
							http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
							return
						}
						next.ServeHTTP(w, r)
					})
				})
				whatsappTemplates.RegisterS2STemplateRoutes(s2s)
			})
		}
		// Tenant export for auth-api's SSO tenant backups; the handler checks INTERNAL_SERVICE_KEY
		// itself (httpware/tenantexport, Options.InternalKey).
		if tenantExport != nil {
			api.Get("/s2s/tenant-export", tenantExport.ServeHTTP)
		}

		// Protected routes - require authentication
		// NOTE: Notifications is a core service included in all subscription plans for free.
		// No RequireActiveSubscription — subscription enforcement is NOT applied.
		// Instead, email sending is rate-limited by subscription plan (max_emails_per_day).
		api.Group(func(protected chi.Router) {
			// Apply auth middleware if configured, otherwise allow API key.
			// A developer bng_*/bng_app_* key is checked FIRST, independently of the two
			// paths below — it's a distinct external-developer path (validated against
			// auth-api, sandbox-capable), never the platform's own internal service key.
			protected.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// A browser WebSocket handshake can't set an Authorization header, so the
					// WhatsApp inbox stream route passes the token as ?access_token= instead.
					// No-op for every other call, which already sets the header.
					if r.Header.Get("Authorization") == "" {
						if qt := r.URL.Query().Get("access_token"); qt != "" {
							r.Header.Set("Authorization", "Bearer "+qt)
						}
					}
					if developerKeyAuth != nil {
						if ctx, isDevKey := developerKeyAuth.TryDeveloperKey(w, r); isDevKey {
							if ctx == nil {
								return // TryDeveloperKey already wrote the error response
							}
							next.ServeHTTP(w, r.WithContext(ctx))
							return
						}
					}
					if authMiddleware != nil {
						authMiddleware.RequireAuth(next).ServeHTTP(w, r)
						return
					}
					// No JWT middleware configured: only the service key gets through (an unset key refuses all).
					if !httpware.ValidServiceKey(r, apiKey) {
						http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
						return
					}
					next.ServeHTTP(w, r)
				})
			})

			// Layer 3: Identity — load/JIT-provision local user with roles & permissions
			if authenticator != nil {
				protected.Use(authenticator.RequireAuth)
			}

			// Platform admin routes (superuser-only)
			protected.Route("/platform", func(platform chi.Router) {
				if authenticator != nil {
					platform.Use(authenticator.RequireRoles(identity.RoleSuperAdmin))
				}
				platformProviders.RegisterPlatformProviderRoutes(platform)
				if whatsappTemplates != nil {
					whatsappTemplates.RegisterWhatsAppTemplateRoutes(platform)
				}
				if serviceConfig != nil {
					serviceConfig.RegisterPlatformRoutes(platform)
					serviceConfig.RegisterTenantConfigRoutes(platform)
				}
				if encryptionKey != nil {
					encryptionKey.RegisterPlatformRoutes(platform)
				}
				if mailDelivery != nil {
					mailDelivery.RegisterPlatformRoutes(platform)
				}
				// WhatsApp costs: Meta's charges next to tenant credits (platform owners only).
				if whatsappCosts != nil {
					whatsappCosts.RegisterPlatformRoutes(platform)
				}
			})

			// Base group for tenant-scoped operations
			protected.Group(func(tenantRouter chi.Router) {
				tenantRouter.Use(tenantContext())
				tenantRouter.Use(outletKeyLimit)
				if outletView != nil {
					tenantRouter.Use(outletView)
				}

				// JIT tenant sync: ensure tenant exists in local DB when slug is in context.
				// Every Use on this group must come before its first route (chi panics otherwise).
				if tenantSyncer != nil {
					tenantRouter.Use(func(next http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							slug := httpware.GetTenantSlug(r.Context())
							if slug != "" {
								if _, err := tenantSyncer.SyncTenant(r.Context(), slug); err != nil {
									log.Warn("tenant sync failed during request", zap.String("tenant_slug", slug), zap.Error(err))
								}
							}
							next.ServeHTTP(w, r)
						})
					})
				}

				// Analytics (tenant-scoped; platform owners may pick a tenant or ask for all). Mounted
				// inside tenantContext so the platform-owner flag is set: outside it the tenant
				// switcher was ignored and every admin saw only their own tenant's numbers.
				tenantRouter.Route("/analytics", func(analyticsRouter chi.Router) {
					if authenticator != nil {
						analyticsRouter.Use(authenticator.RequirePermissions(identity.PermAnalyticsRead))
					}
					analyticsRouter.Get("/delivery", analytics.Delivery)
					analyticsRouter.Get("/delivery/{tenantId}", analytics.Delivery)
					analyticsRouter.Get("/logs", analytics.Logs)
					analyticsRouter.Get("/logs/{tenantId}", analytics.Logs)
					// Full recipient behind the masked value: managers and admins only, never viewers.
					if authenticator != nil {
						analyticsRouter.With(authenticator.RequirePermissions(identity.PermNotificationsManage)).
							Get("/logs/entry/{logId}/recipient", analytics.LogRecipient)
					}
				})

				// Service-level auth/me — returns user profile with local RBAC roles & permissions
				tenantRouter.Get("/auth/me", authMeHandler.GetMe)

				tenantRouter.Route("/notifications", func(notif chi.Router) {
					notif.Group(func(send chi.Router) {
						if authenticator != nil {
							send.Use(authenticator.RequirePermissions(identity.PermNotificationsSend))
						}
						// Rate limiting is applied PER-CHANNEL inside Enqueue (handler), keyed by
						// the actual message channel: only email (email_notifications_per_day) and
						// webhook (webhook_calls_per_day) are plan-rate-limited; SMS/WhatsApp are
						// credit-based and push is never blocked (see channelRateLimitKey). A
						// route-level blanket limiter is intentionally NOT used here because it would
						// also block SMS/push/WhatsApp once the email cap is hit, violating policy.
						send.Post("/messages", notifications.Enqueue)
						// The same text a send would carry, for a tenant that sends from its own
						// mailbox or SMS account; nothing is sent or charged.
						send.Post("/messages/render", notifications.Render)
					})
					// Remaining credits of the caller's own tenant (read only). A signed-in user
					// needs the read permission; a tenant API key needs the notifications:read or
					// notifications:write scope, checked in the handler (developer keys skip
					// RequirePermissions). The tenant always comes from the credential.
					notif.Group(func(read chi.Router) {
						if authenticator != nil {
							read.Use(authenticator.RequirePermissions(identity.PermNotificationsRead))
						}
						read.Get("/credits", notifications.CreditBalances)
					})
				})

				// Sandbox: inspect what a sandbox App token has "sent" — same auth/permission
				// stack as sending, since it's just a read view over the same tenant's activity.
				tenantRouter.Route("/sandbox", func(sb chi.Router) {
					if authenticator != nil {
						sb.Use(authenticator.RequirePermissions(identity.PermNotificationsSend))
					}
					sb.Get("/messages", notifications.ListSandboxMessages)
				})

				// WhatsApp inbox — tenant-wide (any staff with the read/reply permission sees the
				// whole tenant's conversations, no per-assignee filtering in v1).
				if whatsappInbox != nil {
					tenantRouter.Route("/whatsapp/conversations", func(wa chi.Router) {
						if authenticator != nil {
							wa.Use(authenticator.RequirePermissions(identity.PermWhatsAppInboxRead))
						}
						wa.Get("/", whatsappInbox.ListConversations)
						wa.Get("/stream", whatsappInbox.StreamInbox)
						wa.Get("/ticketing", whatsappInbox.TicketingStatus)
						wa.Get("/sync", whatsappInbox.SyncMessages)
						wa.Get("/{conversationId}", whatsappInbox.GetConversation)
						wa.Get("/{conversationId}/messages", whatsappInbox.ListMessages)
						wa.Post("/{conversationId}/read", whatsappInbox.MarkRead)
						wa.Group(func(reply chi.Router) {
							if authenticator != nil {
								reply.Use(authenticator.RequirePermissions(identity.PermWhatsAppInboxReply))
							}
							reply.Post("/{conversationId}/messages", whatsappInbox.Reply)
							// Convert to ticket: opens (or finds) the support ticket for a
							// customer message in ticketing-api, keyed on its WhatsApp id.
							reply.Post("/{conversationId}/ticket", whatsappInbox.ConvertToTicket)
						})
					})
				}

				// WhatsApp inbox backup to the business's Google Drive: its owner and admins only.
				if whatsappInbox != nil && whatsappInbox.Backup != nil {
					tenantRouter.Route("/whatsapp/inbox-backup", func(bk chi.Router) {
						if authenticator != nil {
							bk.Use(authenticator.RequireRoles(identity.RoleAdmin, "owner"))
						}
						bk.Get("/", whatsappInbox.Backup.Status)
						bk.Post("/google/connect", whatsappInbox.Backup.Connect)
						bk.Post("/google/complete", whatsappInbox.Backup.Complete)
						bk.Delete("/", whatsappInbox.Backup.Disconnect)
					})
				}

				// Broadcasts, occasions and dashboard banners, one route set for every sender: the
				// platform tenant acting as itself sends as the platform (to tenants), any other
				// acting tenant to its own customers or staff (see BroadcastHandler.sender).
				// Writing needs the broadcasts manage permission; approving needs approve.
				if broadcastsH != nil {
					tenantRouter.Group(func(bc chi.Router) {
						approve := func(next http.Handler) http.Handler { return next }
						if authenticator != nil {
							bc.Use(authenticator.RequirePermissions(identity.PermBroadcastsManage))
							approve = authenticator.RequirePermissions(identity.PermBroadcastsApprove)
						}
						broadcastsH.RegisterRoutes(bc, approve)
						if announcementsH != nil {
							announcementsH.RegisterTenantRoutes(bc)
						}
					})
				}

				// Tenant provider selection and settings
				providersRead := func(next http.Handler) http.Handler { return next }
				providersManage := providersRead
				if authenticator != nil {
					providersRead = authenticator.RequirePermissions(identity.PermProvidersRead)
					providersManage = authenticator.RequirePermissions(identity.PermProvidersManage)
				}
				tenantProviders.RegisterTenantProviderRoutes(tenantRouter, providersRead, providersManage)

				// WhatsApp Business account connection. Balances, plans and purchases are owned by
				// subscriptions-api (GET /credits, POST /credits/{service}/purchase there).
				if whatsappEmbeddedSignup != nil {
					tenantRouter.Route("/billing/whatsapp", func(wa chi.Router) {
						if authenticator != nil {
							wa.Use(authenticator.RequirePermissions(identity.PermBillingManage))
						}
						wa.Use(handlers.OutletConnection)
						wa.Post("/embedded-signup/complete", whatsappEmbeddedSignup.Complete)
						// Links a number from the Codevertex verified portfolio to the tenant named
						// in X-Tenant-ID; the handler refuses anyone but a platform owner.
						wa.Post("/managed-link", whatsappEmbeddedSignup.ManagedLink)
						// Registers the tenant's linked number on Cloud API again (platform owners
						// only), for a number Meta reports as not registered.
						wa.Post("/reregister", whatsappEmbeddedSignup.Reregister)
						// The number's live Cloud API state, for the settings page.
						wa.Get("/registration", whatsappEmbeddedSignup.RegistrationStatus)
						// The number several businesses share belongs to no tenant, so it is checked
						// and put to work here (platform owners only).
						wa.Get("/shared-number", whatsappEmbeddedSignup.SharedNumber)
						wa.Post("/shared-number/activate", whatsappEmbeddedSignup.ActivateSharedNumber)
						// Which WhatsApp notices the Meta app sends us, one list for every account
						// (platform owners only).
						wa.Get("/webhook-fields", whatsappEmbeddedSignup.WebhookFields)
						wa.Post("/webhook-fields", whatsappEmbeddedSignup.SubscribeWebhookFields)
						// In-app re-verification (platform owners only): send a code by SMS or
						// voice, then verify it, which also registers the number again.
						wa.Post("/verification/request", whatsappEmbeddedSignup.RequestVerificationCode)
						wa.Post("/verification/verify", whatsappEmbeddedSignup.VerifyCode)
						// Removes the tenant's own connection (and releases it on Meta when it exists).
						wa.Delete("/connection", whatsappEmbeddedSignup.Disconnect)
					})
				}

				// Settings routes
				tenantRouter.Route("/settings", func(s chi.Router) {
					if authenticator != nil {
						s.Use(authenticator.RequirePermissions(identity.PermSettingsRead))
					}
					s.Get("/security", settings.GetSecuritySettings)
					if webhooks != nil {
						s.Get("/webhooks", webhooks.Config)
					}
					// The tenant's own WhatsApp templates (status and sync to its own WABA): tenant
					// admins only, the same billing-manage permission that connects the number.
					// The same guard covers the number's business profile (name, photo, about).
					adminOnly := func(next http.Handler) http.Handler { return next }
					if authenticator != nil {
						adminOnly = authenticator.RequirePermissions(identity.PermBillingManage)
					}
					if whatsappTemplates != nil {
						whatsappTemplates.RegisterTenantTemplateRoutes(s, adminOnly)
					}
					if whatsappProfile != nil {
						whatsappProfile.RegisterRoutes(s, adminOnly)
					}
				})

				// Notification-type preferences (per-tenant toggles feeding the worker's
				// dispatch gate): reads need settings-read, writes settings-manage.
				if notificationPrefs != nil {
					tenantRouter.Group(func(prefRead chi.Router) {
						if authenticator != nil {
							prefRead.Use(authenticator.RequirePermissions(identity.PermSettingsRead))
						}
						prefRead.Get("/notification-preferences", notificationPrefs.List)
					})
					tenantRouter.Group(func(prefWrite chi.Router) {
						if authenticator != nil {
							prefWrite.Use(authenticator.RequirePermissions(identity.PermSettingsManage))
						}
						prefWrite.Put("/notification-preferences", notificationPrefs.Upsert)
						prefWrite.Delete("/notification-preferences/*", notificationPrefs.Reset)
					})
				}

				// Push notification device token management
				if deviceTokens != nil {
					tenantRouter.Route("/push/tokens", func(push chi.Router) {
						push.Post("/", deviceTokens.RegisterToken)
						push.Get("/", deviceTokens.ListTokens)
						push.Delete("/", deviceTokens.DeleteToken)
					})
				}

				// RBAC management routes
				if rbacHandler != nil {
					tenantRouter.Group(func(rbacRouter chi.Router) {
						if authenticator != nil {
							rbacRouter.Use(authenticator.RequirePermissions(identity.PermUsersManage))
						}
						rbacHandler.RegisterRoutes(rbacRouter)
					})
				}
			})
		})
	})

	return r
}

// tenantContext puts the caller's tenant (and platform-owner flag) from their token into the
// request context, as every tenant-scoped route expects.
func tenantContext() func(http.Handler) http.Handler {
	return httpware.TenantV2(httpware.TenantConfig{
		ClaimsExtractor: func(ctx context.Context) (tenantID, tenantSlug string, isPlatformOwner bool, ok bool) {
			claims, found := authclient.ClaimsFromContext(ctx)
			if !found {
				return "", "", false, false
			}
			// Privileged: the signed is_platform_owner claim only. auth-api sets it for admin-tier
			// roles in the platform tenant, and for platform App keys (role superuser; the shared
			// internal service key producers send with is one). Never the platform tenant's slug
			// alone: that made every plain member of codevertex act for any tenant (security audit
			// 2026-11-10). Never IsService alone either: every App key is a service caller, a
			// tenant's own key included, and that let a tenant's key read and send for any tenant
			// through X-Tenant-ID or the body tenant (2026-12-24).
			isPO := claims.ActsForAnyTenant()
			return claims.TenantID, claims.GetTenantSlug(), isPO, true
		},
		URLParamFunc: chi.URLParam,
		Required:     false, // Make optional to allow platform owners to bypass
	})
}
