package api

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/platform/webhook"
	"github.com/goatkit/goatflow/internal/repository"
)

func init() {
	routing.RegisterHandler("handleAdminIdentityProviders", handleAdminIdentityProviders)
	routing.RegisterHandler("handleAdminIdentityProviderNew", handleAdminIdentityProviderNew)
	routing.RegisterHandler("handleAdminIdentityProviderCreate", handleAdminIdentityProviderCreate)
	routing.RegisterHandler("handleAdminIdentityProviderEdit", handleAdminIdentityProviderEdit)
	routing.RegisterHandler("handleAdminIdentityProviderUpdate", handleAdminIdentityProviderUpdate)
	routing.RegisterHandler("handleAdminIdentityProviderDelete", handleAdminIdentityProviderDelete)
	routing.RegisterHandler("handleAdminIdentityProviderToggle", handleAdminIdentityProviderToggle)
}

// handleAdminIdentityProviders lists all identity providers.
func handleAdminIdentityProviders(c *gin.Context) {
	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	providers, err := repo.ListProviders()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to fetch identity providers")
		return
	}

	providerList := make([]gin.H, 0, len(providers))
	for _, p := range providers {
		orgStr := "Global"
		if p.OrgID != nil {
			orgStr = fmt.Sprintf("Org %d", *p.OrgID)
		}
		providerList = append(providerList, gin.H{
			"ID":            p.ID,
			"OrgID":         p.OrgID,
			"OrgStr":        orgStr,
			"Name":          p.Name,
			"ProviderType":  p.ProviderType,
			"ClientID":      p.ClientID,
			"DiscoveryURL":  p.DiscoveryURL,
			"Scopes":        p.Scopes,
			"Enabled":       p.Enabled,
			"AutoProvision": p.AutoProvision,
			"CreateTime":    p.CreateTime.Format("2006-01-02 15:04"),
		})
	}

	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/identity_providers.pongo2", pongo2.Context{
		"Providers":  providerList,
		"ActivePage": "admin",
	})
}

// handleAdminIdentityProviderNew shows the new provider form.
func handleAdminIdentityProviderNew(c *gin.Context) {
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/identity_provider_form.pongo2", pongo2.Context{
		"ActivePage": "admin",
		"FormAction": "/admin/identity-providers",
		"Method":     "POST",
	})
}

// handleAdminIdentityProviderCreate creates a new identity provider.
func handleAdminIdentityProviderCreate(c *gin.Context) {
	name := strings.TrimSpace(c.PostForm("name"))
	providerType := c.PostForm("provider_type")
	clientID := strings.TrimSpace(c.PostForm("client_id"))
	discoveryURL := strings.TrimSpace(c.PostForm("discovery_url"))
	signingCert := strings.TrimSpace(c.PostForm("signing_cert"))
	privateKey := strings.TrimSpace(c.PostForm("private_key"))
	entityID := strings.TrimSpace(c.PostForm("entity_id"))
	acsURL := strings.TrimSpace(c.PostForm("acs_url"))
	scopes := strings.TrimSpace(c.PostForm("scopes"))
	clientSecret := c.PostForm("client_secret")
	claimEmail := strings.TrimSpace(c.PostForm("user_claim_email"))
	claimName := strings.TrimSpace(c.PostForm("user_claim_name"))
	claimGroups := strings.TrimSpace(c.PostForm("user_claim_groups"))
	idpMetadataXML := strings.TrimSpace(c.PostForm("idp_metadata_xml"))
	enabled := c.PostForm("enabled") == "1"
	autoProvision := c.PostForm("auto_provision") == "1"
	userTable := c.PostForm("user_table")
	if userTable == "" {
		userTable = "users"
	}

	if name == "" || providerType == "" || (clientID == "" && providerType != "saml2") {
		sendErrorResponse(c, http.StatusBadRequest, "Name, provider type, and client ID are required")
		return
	}

	switch providerType {
	case "oidc", "google", "github", "saml2":
		// valid
	default:
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider type")
		return
	}

	var orgID *uint
	if orgIDStr := c.PostForm("org_id"); orgIDStr != "" {
		if id, err := strconv.ParseUint(orgIDStr, 10, 64); err == nil && id > 0 {
			u := uint(id)
			orgID = &u
		}
	}

	// The server fetches these URLs on every /auth/:id request, so they
	// must not point at internal services.
	if providerType == "oidc" && discoveryURL != "" {
		if err := validateIdPURL(discoveryURL); err != nil {
			sendErrorResponse(c, http.StatusBadRequest, "Invalid discovery URL: "+err.Error())
			return
		}
	}
	// SAML2: require metadata URL or XML, plus signing cert and private key
	if providerType == "saml2" {
		if discoveryURL == "" && idpMetadataXML == "" {
			sendErrorResponse(c, http.StatusBadRequest, "Metadata URL or XML is required for SAML2 providers")
			return
		}
		if discoveryURL != "" {
			if err := validateIdPURL(discoveryURL); err != nil {
				sendErrorResponse(c, http.StatusBadRequest, "Invalid metadata URL: "+err.Error())
				return
			}
		}
		if signingCert == "" {
			sendErrorResponse(c, http.StatusBadRequest, "Signing certificate is required for SAML2 providers")
			return
		}
		if privateKey == "" {
			sendErrorResponse(c, http.StatusBadRequest, "Private key is required for SAML2 providers")
			return
		}
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}
	now := time.Now()
	p := &models.IdentityProvider{
		Name:            name,
		ProviderType:    providerType,
		ClientID:        clientID,
		ClientSecret:    clientSecret,
		DiscoveryURL:    discoveryURL,
		SigningCert:     signingCert,
		PrivateKey:      privateKey,
		EntityID:        entityID,
		IdPMetadataXML:  idpMetadataXML,
		ACSURL:          acsURL,
		Scopes:          scopes,
		UserClaimEmail:  claimEmail,
		UserClaimName:   claimName,
		UserClaimGroups: claimGroups,
		OrgID:           orgID,
		Enabled:         enabled,
		AutoProvision:   autoProvision,
		UserTable:       userTable,
		CreateTime:      now,
		CreateBy:        uint(actorID),
		ChangeTime:      now,
		ChangeBy:        uint(actorID),
	}

	repo := repository.NewIdentityProviderRepository(db)
	if err := repo.CreateProvider(p); err != nil {
		log.Printf("identity provider create: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to create provider")
		return
	}

	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.identity_provider.create",
		Outcome:     audit.OutcomeSuccess,
		TargetType:  "identity_provider",
		TargetID:    strconv.FormatUint(uint64(p.ID), 10),
		TargetLabel: p.Name,
		Details:     map[string]any{"fields": audit.Snapshot(idpAuditFields(p))},
	})
	c.JSON(http.StatusOK, gin.H{"success": true, "id": p.ID})
}

// handleAdminIdentityProviderEdit shows the edit form for an existing provider.
func handleAdminIdentityProviderEdit(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	p, err := repo.GetProvider(uint(id))
	if err != nil {
		sendErrorResponse(c, http.StatusNotFound, "Identity provider not found")
		return
	}

	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/identity_provider_form.pongo2", pongo2.Context{
		"ActivePage": "admin",
		"FormAction": "/admin/identity-providers/" + idStr,
		"Method":     "PUT",
		"Provider": gin.H{
			"ID":              p.ID,
			"OrgID":           p.OrgID,
			"Name":            p.Name,
			"IdPMetadataXML":  p.IdPMetadataXML,
			"SigningCert":     p.SigningCert,
			"HasPrivateKey":   p.PrivateKey != "",
			"EntityID":        p.EntityID,
			"ACSURL":          p.ACSURL,
			"UserTable":       p.UserTable,
			"ProviderType":    p.ProviderType,
			"ClientID":        p.ClientID,
			"HasClientSecret": p.ClientSecret != "",
			"DiscoveryURL":    p.DiscoveryURL,
			"Scopes":          p.Scopes,
			"UserClaimEmail":  p.UserClaimEmail,
			"UserClaimName":   p.UserClaimName,
			"UserClaimGroups": p.UserClaimGroups,
			"Enabled":         p.Enabled,
			"AutoProvision":   p.AutoProvision,
		},
	})
}

// handleAdminIdentityProviderUpdate updates an existing identity provider.
func handleAdminIdentityProviderUpdate(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	name := strings.TrimSpace(c.PostForm("name"))
	providerType := c.PostForm("provider_type")
	clientID := strings.TrimSpace(c.PostForm("client_id"))
	discoveryURL := strings.TrimSpace(c.PostForm("discovery_url"))
	signingCert := strings.TrimSpace(c.PostForm("signing_cert"))
	privateKey := strings.TrimSpace(c.PostForm("private_key"))
	entityID := strings.TrimSpace(c.PostForm("entity_id"))
	acsURL := strings.TrimSpace(c.PostForm("acs_url"))
	scopes := strings.TrimSpace(c.PostForm("scopes"))
	clientSecret := c.PostForm("client_secret")
	claimEmail := strings.TrimSpace(c.PostForm("user_claim_email"))
	idpMetadataXML := strings.TrimSpace(c.PostForm("idp_metadata_xml"))
	claimName := strings.TrimSpace(c.PostForm("user_claim_name"))
	claimGroups := strings.TrimSpace(c.PostForm("user_claim_groups"))
	enabled := c.PostForm("enabled") == "1"
	autoProvision := c.PostForm("auto_provision") == "1"
	userTable := c.PostForm("user_table")
	if userTable == "" {
		userTable = "users"
	}

	if name == "" || providerType == "" || (clientID == "" && providerType != "saml2") {
		sendErrorResponse(c, http.StatusBadRequest, "Name, provider type, and client ID are required")
		return
	}

	switch providerType {
	case "oidc", "google", "github", "saml2":
		// valid
	default:
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider type")
		return
	}

	var orgID *uint
	if orgIDStr := c.PostForm("org_id"); orgIDStr != "" {
		if oid, err := strconv.ParseUint(orgIDStr, 10, 64); err == nil && oid > 0 {
			u := uint(oid)
			orgID = &u
		}
	}

	if providerType == "oidc" && discoveryURL != "" {
		if err := validateIdPURL(discoveryURL); err != nil {
			sendErrorResponse(c, http.StatusBadRequest, "Invalid discovery URL: "+err.Error())
			return
		}
	}
	// SAML2: auto-generate cert/key if not provided, accept metadata URL or XML
	if providerType == "saml2" {
		if discoveryURL == "" && idpMetadataXML == "" {
			sendErrorResponse(c, http.StatusBadRequest, "Metadata URL or XML is required for SAML2 providers")
			return
		}
		if discoveryURL != "" {
			if err := validateIdPURL(discoveryURL); err != nil {
				sendErrorResponse(c, http.StatusBadRequest, "Invalid metadata URL: "+err.Error())
				return
			}
		}
		if signingCert == "" || privateKey == "" {
			genCert, genKey, err := generateSAMLKeyPair()
			if err != nil {
				sendErrorResponse(c, http.StatusInternalServerError, "Failed to generate SAML key pair")
				return
			}
			signingCert = genCert
			privateKey = genKey
		}
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	p, err := repo.GetProvider(uint(id))
	if err != nil {
		sendErrorResponse(c, http.StatusNotFound, "Identity provider not found")
		return
	}
	before := idpAuditFields(p)

	p.IdPMetadataXML = idpMetadataXML
	p.Name = name
	p.ProviderType = providerType
	p.ClientID = clientID
	if clientSecret != "" {
		p.ClientSecret = clientSecret
	}
	p.DiscoveryURL = discoveryURL
	// Preserve existing cert/key if form sends empty (password fields aren't pre-filled)
	if signingCert != "" {
		p.SigningCert = signingCert
	}
	if privateKey != "" {
		p.PrivateKey = privateKey
	}
	p.EntityID = entityID
	p.ACSURL = acsURL
	p.Scopes = scopes
	p.UserClaimEmail = claimEmail
	p.UserClaimName = claimName
	p.UserClaimGroups = claimGroups
	p.OrgID = orgID
	p.Enabled = enabled
	p.AutoProvision = autoProvision
	p.UserTable = userTable
	p.ChangeTime = time.Now()
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}
	p.ChangeBy = uint(actorID)

	if err := repo.UpdateProvider(p); err != nil {
		log.Printf("identity provider update: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to update provider")
		return
	}

	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.identity_provider.update",
		Outcome:     audit.OutcomeSuccess,
		TargetType:  "identity_provider",
		TargetID:    strconv.FormatUint(uint64(p.ID), 10),
		TargetLabel: p.Name,
		Details:     map[string]any{"changes": audit.Changes(before, idpAuditFields(p))},
	})
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// handleAdminIdentityProviderDelete deletes an identity provider.
func handleAdminIdentityProviderDelete(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	existing, getErr := repo.GetProvider(uint(id))
	if err := repo.DeleteProvider(uint(id)); err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to delete provider")
		return
	}

	ev := audit.Event{
		Category:   audit.CategoryAdmin,
		Action:     "admin.identity_provider.delete",
		Outcome:    audit.OutcomeSuccess,
		TargetType: "identity_provider",
		TargetID:   strconv.FormatUint(id, 10),
	}
	if getErr == nil && existing != nil {
		ev.TargetLabel = existing.Name
		ev.Details = map[string]any{"fields": audit.Snapshot(idpAuditFields(existing))}
	}
	audit.RecordRequest(c, ev)
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// handleAdminIdentityProviderToggle enables or disables a provider.
func handleAdminIdentityProviderToggle(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		sendErrorResponse(c, http.StatusBadRequest, "Invalid provider ID")
		return
	}

	action := c.Param("action")
	if action != "enable" && action != "disable" {
		sendErrorResponse(c, http.StatusBadRequest, "Invalid action")
		return
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database unavailable")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	p, err := repo.GetProvider(uint(id))
	if err != nil {
		sendErrorResponse(c, http.StatusNotFound, "Provider not found")
		return
	}

	wasEnabled := p.Enabled
	if action == "enable" {
		p.Enabled = true
	} else {
		p.Enabled = false
	}
	p.ChangeTime = time.Now()
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}
	p.ChangeBy = uint(actorID)

	if err := repo.UpdateProvider(p); err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to update provider")
		return
	}

	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.identity_provider." + action,
		Outcome:     audit.OutcomeSuccess,
		TargetType:  "identity_provider",
		TargetID:    strconv.FormatUint(uint64(p.ID), 10),
		TargetLabel: p.Name,
		Details: map[string]any{"changes": audit.Changes(
			map[string]any{"enabled": wasEnabled}, map[string]any{"enabled": p.Enabled})},
	})
	c.JSON(http.StatusOK, gin.H{"success": true, "enabled": p.Enabled})
}

// idpAuditFields lists a provider's settings for the audit log. The client
// secret and private key keep sensitive names so audit redacts them; the
// certificate and IdP metadata appear only as digests.
func idpAuditFields(p *models.IdentityProvider) map[string]any {
	var orgID any
	if p.OrgID != nil {
		orgID = *p.OrgID
	}
	return map[string]any{
		"name":                p.Name,
		"provider_type":       p.ProviderType,
		"client_id":           p.ClientID,
		"client_secret":       p.ClientSecret,
		"discovery_url":       p.DiscoveryURL,
		"signing_cert_sha256": idpAuditDigest(p.SigningCert),
		"private_key":         p.PrivateKey,
		"entity_id":           p.EntityID,
		"idp_metadata_sha256": idpAuditDigest(p.IdPMetadataXML),
		"acs_url":             p.ACSURL,
		"scopes":              p.Scopes,
		"user_claim_email":    p.UserClaimEmail,
		"user_claim_name":     p.UserClaimName,
		"user_claim_groups":   p.UserClaimGroups,
		"org_id":              orgID,
		"enabled":             p.Enabled,
		"auto_provision":      p.AutoProvision,
		"user_table":          p.UserTable,
	}
}

func idpAuditDigest(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// validateIdPURL checks an admin-supplied URL the server will fetch (OIDC
// discovery, SAML metadata): it must be an absolute http(s) URL whose host is
// not an internal address, unless GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS
// allows it. Names that need DNS are checked again on every fetch.
func validateIdPURL(raw string) error {
	u, err := url.ParseRequestURI(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("must be an absolute http or https URL")
	}
	return webhook.CheckTargetHost(u.Hostname())
}

// generateSAMLKeyPair generates a self-signed X.509 certificate and RSA private key for SAML SP signing.
func generateSAMLKeyPair() (certPEM, keyPEM string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", fmt.Errorf("generate RSA key: %w", err)
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName:   "GoatFlow SAML SP",
			Organization: []string{"GoatFlow"},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}

	certBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return "", "", fmt.Errorf("create certificate: %w", err)
	}

	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes}))
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", fmt.Errorf("marshal private key: %w", err)
	}
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes}))
	return certPEM, keyPEM, nil
}
