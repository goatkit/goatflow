package template

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// 100% TEMPLATE COVERAGE TESTS
// Every page template must be tested to ensure it renders without errors.
// =============================================================================

// AllPageTemplates lists every template that must have render coverage.
// When adding a new page template, add it here AND to the corresponding test.
var AllPageTemplates = map[string]bool{
	// Admin templates
	"pages/admin/attachment.pongo2":                    true,
	"pages/admin/customer_companies.pongo2":            true,
	"pages/admin/customer_company_form.pongo2":         true,
	"pages/admin/customer_company_services.pongo2":     true,
	"pages/admin/customer_company_tickets.pongo2":      true,
	"pages/admin/customer_company_users.pongo2":        true,
	"pages/admin/customer_portal_settings.pongo2":      true,
	"pages/admin/customer_user_services.pongo2":        true,
	"pages/admin/customer_users.pongo2":                true,
	"pages/admin/customer_users_import.pongo2":         true,
	"pages/admin/custom_field_form.pongo2":             true,
	"pages/admin/custom_fields.pongo2":                 true,
	"pages/admin/dashboard.pongo2":                     true,
	"pages/admin/dynamic_field_form.pongo2":            true,
	"pages/admin/dynamic_field_screens.pongo2":         true,
	"pages/admin/dynamic_fields.pongo2":                true,
	"pages/admin/dynamic_module.pongo2":                true,
	"pages/admin/email_identities.pongo2":              true,
	"pages/admin/email_queue.pongo2":                   true,
	"pages/admin/group_permissions.pongo2":             true,
	"pages/admin/identity_provider_form.pongo2":        true,
	"pages/admin/identity_providers.pongo2":            true,
	"pages/admin/groups.pongo2":                        true,
	"pages/admin/lookups.pongo2":                       true,
	"pages/admin/marketplace.pongo2":                   true,
	"pages/admin/permissions.pongo2":                   true,
	"pages/admin/permissions_debug.pongo2":             true,
	"pages/admin/permissions_simple.pongo2":            true,
	"pages/admin/permissions_standalone.pongo2":        true,
	"pages/admin/permissions_working.pongo2":           true,
	"pages/admin/priorities.pongo2":                    true,
	"pages/admin/priority.pongo2":                      true,
	"pages/admin/queues.pongo2":                        true,
	"pages/admin/recycle_bin.pongo2":                   true,
	"pages/admin/reports.pongo2":                       true,
	"pages/admin/roadmap.pongo2":                       true,
	"pages/admin/role_permissions.pongo2":              true,
	"pages/admin/role_users.pongo2":                    true,
	"pages/admin/roles.pongo2":                         true,
	"pages/admin/schema_discovery.pongo2":              true,
	"pages/admin/schema_monitoring.pongo2":             true,
	"pages/admin/services.pongo2":                      true,
	"pages/admin/_setup_group_checkboxes.pongo2":       true,
	"pages/admin/setup_assistant.pongo2":               true,
	"pages/admin/setup_task_form.pongo2":               true,
	"pages/admin/setup_wizard.pongo2":                  true,
	"pages/admin/onboard_customer.pongo2":              true,
	"pages/admin/signature_form.pongo2":                true,
	"pages/admin/signatures.pongo2":                    true,
	"pages/admin/sla.pongo2":                           true,
	"pages/admin/state.pongo2":                         true,
	"pages/admin/states.pongo2":                        true,
	"pages/admin/template_attachments.pongo2":          true,
	"pages/admin/template_attachments_overview.pongo2": true,
	"pages/admin/attachment_templates_edit.pongo2":     true,
	"pages/admin/queue_templates.pongo2":               true,
	"pages/admin/queue_templates_edit.pongo2":          true,
	"pages/admin/template_form.pongo2":                 true,
	"pages/admin/template_import.pongo2":               true,
	"pages/admin/template_queues.pongo2":               true,
	"pages/admin/templates.pongo2":                     true,
	"pages/admin/tickets.pongo2":                       true,
	"pages/admin/types.pongo2":                         true,
	"pages/admin/users.pongo2":                         true,
	"pages/admin/notification_events.pongo2":           true,
	"pages/admin/notification_event_form.pongo2":       true,
	"pages/admin/postmaster_filters.pongo2":            true,
	"pages/admin/postmaster_filter_form.pongo2":        true,
	"pages/admin/postmaster_decision_filter.pongo2":    true,
	"pages/admin/audit_log.pongo2":                     true,
	"pages/admin/acl.pongo2":                           true,
	"pages/admin/generic_agent.pongo2":                 true,
	"pages/admin/customer_groups.pongo2":               true,
	"pages/admin/customer_group_edit.pongo2":           true,
	"pages/admin/customer_group_by_group.pongo2":       true,
	"pages/admin/customer_user_groups.pongo2":          true,
	"pages/admin/customer_user_group_edit.pongo2":      true,
	"pages/admin/customer_user_group_by_group.pongo2":  true,
	"pages/admin/dynamic_field_export.pongo2":          true,
	"pages/admin/dynamic_field_import.pongo2":          true,
	"pages/admin/webservices.pongo2":                   true,
	"pages/admin/webservice_form.pongo2":               true,
	"pages/admin/webservice_history.pongo2":            true,
	"pages/admin/webhooks.pongo2":                      true,
	"pages/admin/sessions.pongo2":                      true,
	"pages/admin/system_maintenance.pongo2":            true,
	"pages/admin/system_maintenance_form.pongo2":       true,
	"pages/admin/ticket_attribute_relations.pongo2":    true,
	"pages/admin/plugins.pongo2":                       true,
	"pages/admin/plugin_logs.pongo2":                   true,
	"pages/admin/plugin_uis.pongo2":                    true,
	"pages/admin/processes.pongo2":                     true,
	"pages/admin/process_import.pongo2":                true,
	"pages/admin/process_pipeline.pongo2":              true,
	"pages/admin/process_sla.pongo2":                   true,
	"pages/admin/process_templates.pongo2":             true,
	"pages/plugin_wrapper.pongo2":                      true,
	"pages/calendar/index.pongo2":                      true,

	// Agent templates
	"pages/agent/queues.pongo2":  true,
	"pages/agent/tickets.pongo2": true,

	// Customer templates
	"pages/customer/company_info.pongo2":  true,
	"pages/customer/company_users.pongo2": true,
	"pages/customer/dashboard.pongo2":     true,
	"pages/customer/login.pongo2":         true,
	"pages/customer/login_2fa.pongo2":     true,
	"pages/customer/new_ticket.pongo2":    true,
	"pages/customer/password_form.pongo2": true,
	"pages/customer/register.pongo2":      true,
	"pages/customer/profile.pongo2":       true,
	"pages/customer/ticket_view.pongo2":   true,
	"pages/customer/tickets.pongo2":       true,

	// Dashboard templates
	"pages/dashboard.pongo2": true,

	// Queue templates
	"pages/queues.pongo2":        true,
	"pages/queues/detail.pongo2": true,
	"pages/queues/list.pongo2":   true,

	// Ticket templates
	"pages/ticket_detail.pongo2":  true,
	"pages/tickets.pongo2":        true,
	"pages/tickets/detail.pongo2": true,
	"pages/tickets/list.pongo2":   true,
	"pages/tickets/new.pongo2":    true,

	// Auth/Misc templates
	"pages/error.pongo2":               true,
	"pages/forgot_password.pongo2":     true,
	"pages/login.pongo2":               true,
	"pages/login_2fa.pongo2":           true,
	"pages/password_form.pongo2":       true,
	"pages/profile.pongo2":             true,
	"pages/reset_password.pongo2":      true,
	"pages/settings/api_tokens.pongo2": true,
}

// =============================================================================
// CONTEXT BUILDERS
// =============================================================================

func adminContext() pongo2.Context {
	ctx := baseContext()
	ctx["User"] = map[string]interface{}{
		"ID":       1,
		"Username": "admin",
		"IsAdmin":  true,
	}
	return ctx
}

func agentContext() pongo2.Context {
	ctx := baseContext()
	ctx["User"] = map[string]interface{}{
		"ID":       2,
		"Username": "agent",
		"IsAdmin":  false,
	}
	return ctx
}

func emptySlice() []map[string]interface{} {
	return []map[string]interface{}{}
}

func sampleTicket() map[string]interface{} {
	return map[string]interface{}{
		"id":           123,
		"ID":           123,
		"tn":           "2025010112345678",
		"title":        "Test Ticket",
		"Title":        "Test Ticket",
		"queue":        "Support",
		"Queue":        "Support",
		"state":        "open",
		"State":        "open",
		"priority":     "normal",
		"Priority":     "normal",
		"CustomerUser": "customer@example.com",
		"Owner":        "agent",
		"Created":      time.Now(),
		"Changed":      time.Now(),
	}
}

func sampleGroup() map[string]interface{} {
	return map[string]interface{}{
		"ID":          1,
		"Name":        "Test Group",
		"Comment":     "Test group comment",
		"ValidID":     1,
		"MemberCount": 5,
	}
}

func sampleUser() map[string]interface{} {
	return map[string]interface{}{
		"ID":        1,
		"Login":     "testuser",
		"FirstName": "Test",
		"LastName":  "User",
		"Email":     "test@example.com",
		"ValidID":   1,
		"IsAdmin":   false,
		"Created":   time.Now(),
		"Changed":   time.Now(),
	}
}

func sampleQueue() map[string]interface{} {
	return map[string]interface{}{
		"ID":          1,
		"Name":        "Support",
		"GroupID":     1,
		"ValidID":     1,
		"Comment":     "Main support queue",
		"TicketCount": 10,
	}
}

func sampleCompany() map[string]interface{} {
	return map[string]interface{}{
		"customer_id": "CUST001",
		"name":        "Test Company",
		"street":      "123 Test St",
		"city":        "Test City",
		"zip":         "12345",
		"country":     "USA",
		"url":         "https://example.com",
		"comments":    "Test company",
		"valid_id":    1,
	}
}

func sampleDynamicField() map[string]interface{} {
	return map[string]interface{}{
		"ID":         1,
		"Name":       "TestField",
		"Label":      "Test Field",
		"FieldType":  "Text",
		"ObjectType": "Ticket",
		"Config":     map[string]interface{}{"DefaultValue": "", "MaxLength": 100},
		"ValidID":    1,
	}
}

func sampleArticle() map[string]interface{} {
	return map[string]interface{}{
		"ID":           1,
		"TicketID":     123,
		"ArticleType":  "note-internal",
		"SenderType":   "agent",
		"From":         "agent@example.com",
		"To":           "customer@example.com",
		"Subject":      "Test Article",
		"Body":         "Test body content",
		"ContentType":  "text/plain",
		"Created":      time.Now(),
		"IncomingTime": time.Now(),
	}
}

func sampleService() map[string]interface{} {
	return map[string]interface{}{
		"ID":      1,
		"Name":    "Test Service",
		"Comment": "Test service",
		"ValidID": 1,
	}
}

func sampleSLA() map[string]interface{} {
	return map[string]interface{}{
		"ID":                1,
		"Name":              "Test SLA",
		"Comment":           "Test SLA",
		"FirstResponseTime": 3600,
		"SolutionTime":      86400,
		"ValidID":           1,
	}
}

func sampleRole() map[string]interface{} {
	return map[string]interface{}{
		"ID":      1,
		"Name":    "Test Role",
		"Comment": "Test role",
		"ValidID": 1,
	}
}

func samplePriority() map[string]interface{} {
	return map[string]interface{}{
		"ID":      1,
		"Name":    "normal",
		"Color":   "#0066CC",
		"ValidID": 1,
	}
}

func sampleState() map[string]interface{} {
	return map[string]interface{}{
		"ID":       1,
		"Name":     "open",
		"TypeID":   1,
		"TypeName": "open",
		"ValidID":  1,
	}
}

func sampleType() map[string]interface{} {
	return map[string]interface{}{
		"ID":      1,
		"Name":    "Unclassified",
		"ValidID": 1,
	}
}

func sampleKBArticle() map[string]interface{} {
	return map[string]interface{}{
		"ID":         1,
		"CategoryID": 1,
		"Title":      "Test KB Article",
		"Slug":       "test-kb-article",
		"Content":    "<p>Test content</p>",
		"ViewCount":  100,
		"Published":  true,
		"Created":    time.Now(),
	}
}

func sampleKBCategory() map[string]interface{} {
	return map[string]interface{}{
		"ID":           1,
		"Name":         "General",
		"Description":  "General articles",
		"ArticleCount": 5,
	}
}

func samplePermission() map[string]interface{} {
	return map[string]interface{}{
		"ID":     1,
		"Name":   "ticket_read",
		"Module": "ticket",
		"Action": "read",
	}
}

func sampleEmail() map[string]interface{} {
	return map[string]interface{}{
		"ID":              1,
		"Subject":         "Test Email",
		"Status":          "pending",
		"Recipient":       "test@example.com",
		"LastSMTPMessage": "",
		"CreateTime":      time.Now(),
	}
}

func sampleEmailIdentity() map[string]interface{} {
	return map[string]interface{}{
		"ID":          1,
		"Email":       "support@example.com",
		"DisplayName": "Support Team",
		"ValidID":     1,
	}
}

func sampleAttachment() map[string]interface{} {
	return map[string]interface{}{
		"ID":          1,
		"ArticleID":   1,
		"Filename":    "test.pdf",
		"ContentType": "application/pdf",
		"ContentSize": 1024,
	}
}

func sampleIdentityProvider() map[string]interface{} {
	return map[string]interface{}{
		"ID":              1,
		"Name":            "Google",
		"ProviderType":    "google",
		"ClientID":        "test-client-id",
		"ClientSecret":    "test-client-secret",
		"DiscoveryURL":    "",
		"Scopes":          "openid email profile",
		"UserClaimEmail":  "email",
		"UserClaimName":   "name",
		"UserClaimGroups": "groups",
		"Enabled":         true,
		"AutoProvision":   true,
		"AutoAddToGroup":  "",
		"CreateTime":      time.Now(),
		"CreateBy":        1,
		"ChangeTime":      time.Now(),
		"ChangeBy":        1,
	}
}

// =============================================================================
// ADMIN TEMPLATE TESTS
// =============================================================================

func TestAllAdminTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "admin/attachment",
			template: "pages/admin/attachment.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Attachment"] = sampleAttachment()
				return ctx
			}(),
		},
		{
			name:     "admin/customer_companies",
			template: "pages/admin/customer_companies.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Companies"] = []map[string]interface{}{sampleCompany()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/customer_company_form",
			template: "pages/admin/customer_company_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Company"] = sampleCompany()
				return ctx
			}(),
		},
		{
			name:     "admin/customer_company_services",
			template: "pages/admin/customer_company_services.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Company"] = map[string]interface{}{"CustomerID": "CUST001", "Name": "Test Company", "ValidID": 1}
				ctx["CompanyPath"] = "CUST001"
				ctx["UserCount"] = 1
				ctx["Saved"] = true
				ctx["Services"] = []map[string]interface{}{{
					"ID": 1, "Name": "Email", "Comments": "Mail service", "AssignedCount": 1,
					"Users": []map[string]interface{}{{"UserID": 7, "Login": "jane", "FullName": "Jane Doe", "Assigned": true}},
				}}
				return ctx
			}(),
		},
		{
			name:     "admin/customer_company_tickets",
			template: "pages/admin/customer_company_tickets.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Company"] = map[string]interface{}{"CustomerID": "CUST001", "Name": "Test Company", "ValidID": 2, "ValidName": "invalid"}
				ctx["CompanyPath"] = "CUST001"
				ctx["Tickets"] = []map[string]interface{}{{
					"TN": "2026100110000001", "Title": "Printer down", "State": "open", "StateType": "open",
					"Priority": "3 normal", "Queue": "Raw", "CustomerUser": "jane", "CreateTime": time.Now(),
					"AgeValue": 3, "AgeUnit": "hours",
				}}
				ctx["Total"] = 51
				ctx["Page"] = 1
				ctx["TotalPages"] = 2
				ctx["PrevPage"] = 0
				ctx["NextPage"] = 2
				return ctx
			}(),
		},
		{
			name:     "admin/customer_company_users",
			template: "pages/admin/customer_company_users.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Company"] = map[string]interface{}{"CustomerID": "CUST001", "Name": "Test Company", "ValidID": 1}
				ctx["CompanyPath"] = "CUST001"
				ctx["Users"] = []map[string]interface{}{{
					"ID": 7, "Login": "jane", "Email": "jane@example.com", "FirstName": "Jane", "LastName": "Doe",
					"Phone": "123", "Mobile": "456", "ValidID": 1, "ValidName": "valid", "TicketCount": 4,
				}}
				return ctx
			}(),
		},
		{
			name:     "admin/customer_portal_settings",
			template: "pages/admin/customer_portal_settings.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Settings"] = map[string]interface{}{
					"allow_registration": true,
					"require_approval":   false,
				}
				return ctx
			}(),
		},
		{
			name:     "admin/customer_user_services",
			template: "pages/admin/customer_user_services.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["CustomerUser"] = sampleUser()
				ctx["Services"] = []map[string]interface{}{sampleService()}
				ctx["AllServices"] = []map[string]interface{}{sampleService()}
				return ctx
			}(),
		},
		{
			name:     "admin/customer_users",
			template: "pages/admin/customer_users.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Users"] = []map[string]interface{}{sampleUser()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/dashboard",
			template: "pages/admin/dashboard.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Stats"] = map[string]interface{}{
					"TotalUsers":    10,
					"TotalTickets":  100,
					"TotalQueues":   5,
					"ActiveTickets": 50,
				}
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_field_form",
			template: "pages/admin/dynamic_field_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Field"] = sampleDynamicField()
				ctx["FieldTypes"] = []string{"Text", "Textarea", "Dropdown", "Checkbox"}
				ctx["ValidOptions"] = []map[string]interface{}{{"ID": 1, "Name": "valid"}, {"ID": 2, "Name": "invalid"}}
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_field_screens",
			template: "pages/admin/dynamic_field_screens.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Field"] = sampleDynamicField()
				ctx["Screens"] = []map[string]interface{}{
					{"Name": "AgentTicketPhone", "Active": true},
					{"Name": "AgentTicketEmail", "Active": false},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_fields",
			template: "pages/admin/dynamic_fields.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Fields"] = []map[string]interface{}{sampleDynamicField()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_module",
			template: "pages/admin/dynamic_module.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Module"] = map[string]interface{}{
					"Name":   "TestModule",
					"Active": true,
				}
				return ctx
			}(),
		},
		{
			name:     "admin/email_identities",
			template: "pages/admin/email_identities.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Identities"] = []map[string]interface{}{sampleEmailIdentity()}
				return ctx
			}(),
		},
		{
			name:     "admin/email_queue",
			template: "pages/admin/email_queue.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Emails"] = []map[string]interface{}{sampleEmail()}
				ctx["Stats"] = map[string]interface{}{"pending": 1, "failed": 0}
				return ctx
			}(),
		},
		{
			name:     "admin/group_permissions",
			template: "pages/admin/group_permissions.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Group"] = sampleGroup()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/identity_provider_form",
			template: "pages/admin/identity_provider_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Provider"] = sampleIdentityProvider()
				ctx["FormAction"] = "/admin/identity-providers"
				ctx["Method"] = "POST"
				return ctx
			}(),
		},
		{
			name:     "admin/identity_providers",
			template: "pages/admin/identity_providers.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Providers"] = []map[string]interface{}{sampleIdentityProvider()}
				return ctx
			}(),
		},
		{
			name:     "admin/groups",
			template: "pages/admin/groups.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Groups"] = []map[string]interface{}{sampleGroup()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/lookups",
			template: "pages/admin/lookups.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["LookupType"] = "priorities"
				ctx["Items"] = []map[string]interface{}{samplePriority()}
				return ctx
			}(),
		},
		{
			name:     "admin/permissions",
			template: "pages/admin/permissions.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/permissions_debug",
			template: "pages/admin/permissions_debug.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Debug"] = map[string]interface{}{}
				return ctx
			}(),
		},
		{
			name:     "admin/permissions_simple",
			template: "pages/admin/permissions_simple.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/permissions_standalone",
			template: "pages/admin/permissions_standalone.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/permissions_working",
			template: "pages/admin/permissions_working.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/priorities",
			template: "pages/admin/priorities.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				return ctx
			}(),
		},
		{
			name:     "admin/priority",
			template: "pages/admin/priority.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Priority"] = samplePriority()
				ctx["ValidOptions"] = []map[string]interface{}{{"ID": 1, "Name": "valid"}}
				return ctx
			}(),
		},
		{
			name:     "admin/queues",
			template: "pages/admin/queues.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/recycle_bin",
			template: "pages/admin/recycle_bin.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["entries"] = []map[string]interface{}{}
				return ctx
			}(),
		},
		{
			name:     "admin/reports",
			template: "pages/admin/reports.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/roadmap",
			template: "pages/admin/roadmap.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/role_permissions",
			template: "pages/admin/role_permissions.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Role"] = sampleRole()
				ctx["Permissions"] = []map[string]interface{}{samplePermission()}
				ctx["AllPermissions"] = []map[string]interface{}{samplePermission()}
				return ctx
			}(),
		},
		{
			name:     "admin/role_users",
			template: "pages/admin/role_users.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Role"] = sampleRole()
				ctx["Users"] = []map[string]interface{}{sampleUser()}
				ctx["AllUsers"] = []map[string]interface{}{sampleUser()}
				return ctx
			}(),
		},
		{
			name:     "admin/roles",
			template: "pages/admin/roles.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Roles"] = []map[string]interface{}{sampleRole()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/schema_discovery",
			template: "pages/admin/schema_discovery.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/schema_monitoring",
			template: "pages/admin/schema_monitoring.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/services",
			template: "pages/admin/services.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Services"] = []map[string]interface{}{sampleService()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/signatures",
			template: "pages/admin/signatures.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Signatures"] = []map[string]interface{}{
					{"ID": 1, "Name": "Default Signature", "Text": "Best regards", "ValidID": 1},
				}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/signature_form",
			template: "pages/admin/signature_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Signature"] = map[string]interface{}{
					"ID":      0,
					"Name":    "",
					"Text":    "",
					"ValidID": 1,
				}
				ctx["IsNew"] = true
				ctx["ValidOptions"] = []map[string]interface{}{
					{"ID": 1, "Name": "valid"},
					{"ID": 2, "Name": "invalid"},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/sla",
			template: "pages/admin/sla.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["SLAs"] = []map[string]interface{}{sampleSLA()}
				ctx["Search"] = ""
				ctx["Status"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/state",
			template: "pages/admin/state.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["State"] = sampleState()
				ctx["StateTypes"] = []map[string]interface{}{{"ID": 1, "Name": "open"}}
				ctx["ValidOptions"] = []map[string]interface{}{{"ID": 1, "Name": "valid"}}
				return ctx
			}(),
		},
		{
			name:     "admin/states",
			template: "pages/admin/states.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["States"] = []map[string]interface{}{sampleState()}
				return ctx
			}(),
		},
		{
			name:     "admin/tickets",
			template: "pages/admin/tickets.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/templates",
			template: "pages/admin/templates.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Templates"] = []map[string]interface{}{}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/template_form",
			template: "pages/admin/template_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Template"] = map[string]interface{}{
					"ID":             0,
					"Name":           "",
					"Subject":        "",
					"Body":           "",
					"ContentType":    "text/plain",
					"TemplateTypeID": 1,
					"ValidID":        1,
				}
				ctx["IsNew"] = true
				ctx["TemplateTypes"] = []map[string]interface{}{
					{"ID": 1, "Name": "Answer"},
					{"ID": 2, "Name": "Create"},
				}
				ctx["ValidOptions"] = []map[string]interface{}{
					{"ID": 1, "Name": "valid"},
					{"ID": 2, "Name": "invalid"},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/template_import",
			template: "pages/admin/template_import.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/template_queues",
			template: "pages/admin/template_queues.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Template"] = map[string]interface{}{
					"ID":   1,
					"Name": "Test Template",
				}
				ctx["Queues"] = []map[string]interface{}{}
				ctx["AssignedQueueIDs"] = []int{}
				return ctx
			}(),
		},
		{
			name:     "admin/template_attachments",
			template: "pages/admin/template_attachments.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Template"] = map[string]interface{}{
					"ID":   1,
					"Name": "Test Template",
				}
				ctx["Attachments"] = []map[string]interface{}{}
				return ctx
			}(),
		},
		{
			name:     "admin/template_attachments_overview",
			template: "pages/admin/template_attachments_overview.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Templates"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Template", "TemplateType": "Answer", "AttachmentCount": 2},
				}
				ctx["Attachments"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Attachment", "Filename": "test.pdf", "TemplateCount": 1},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/attachment_templates_edit",
			template: "pages/admin/attachment_templates_edit.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Attachment"] = map[string]interface{}{
					"ID":       1,
					"Name":     "Test Attachment",
					"Filename": "test.pdf",
				}
				ctx["Templates"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Template", "TemplateType": "Answer"},
				}
				ctx["AssignedTemplateIDs"] = []int{1}
				return ctx
			}(),
		},
		{
			name:     "admin/queue_templates",
			template: "pages/admin/queue_templates.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Queues"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Queue", "TemplateCount": 3},
				}
				ctx["Templates"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Template", "TemplateType": "Answer", "QueueCount": 2},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/queue_templates_edit",
			template: "pages/admin/queue_templates_edit.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Queue"] = map[string]interface{}{
					"ID":   1,
					"Name": "Test Queue",
				}
				ctx["Templates"] = []map[string]interface{}{
					{"ID": 1, "Name": "Test Template", "TemplateType": "Answer"},
				}
				ctx["AssignedTemplateIDs"] = []int{1}
				return ctx
			}(),
		},
		{
			name:     "admin/types",
			template: "pages/admin/types.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Types"] = []map[string]interface{}{sampleType()}
				return ctx
			}(),
		},
		{
			name:     "admin/users",
			template: "pages/admin/users.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Users"] = []map[string]interface{}{sampleUser()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/notification_events",
			template: "pages/admin/notification_events.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Events"] = []map[string]interface{}{
					{
						"ID":         1,
						"Name":       "Test Notification",
						"Comments":   "Test comment",
						"ValidID":    1,
						"ChangeTime": "2024-01-01 12:00:00",
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/notification_event_form",
			template: "pages/admin/notification_event_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Event"] = nil
				ctx["TicketEvents"] = []string{"TicketCreate", "TicketUpdate", "TicketDelete"}
				ctx["ArticleEvents"] = []string{"ArticleCreate", "ArticleSend"}
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["States"] = []map[string]interface{}{sampleState()}
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				ctx["Types"] = []map[string]interface{}{sampleType()}
				ctx["Agents"] = []map[string]interface{}{sampleUser()}
				ctx["Groups"] = []map[string]interface{}{sampleGroup()}
				ctx["Roles"] = []map[string]interface{}{sampleRole()}
				ctx["Languages"] = []map[string]interface{}{
					{"Name": "en"},
					{"Name": "de"},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/postmaster_filters",
			template: "pages/admin/postmaster_filters.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Filters"] = []map[string]interface{}{
					{
						"ID":         1,
						"Name":       "Test Filter",
						"Comment":    "Test comment",
						"ValidID":    1,
						"ChangeTime": "2024-01-01 12:00:00",
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/postmaster_filter_form",
			template: "pages/admin/postmaster_filter_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Filter"] = nil
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["States"] = []map[string]interface{}{sampleState()}
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				ctx["Types"] = []map[string]interface{}{sampleType()}
				ctx["HeaderFields"] = []string{"From", "To", "Subject", "X-Priority"}
				ctx["SetFields"] = []string{"Queue", "State", "Priority", "Type"}
				return ctx
			}(),
		},
		{
			name:     "admin/postmaster_decision_filter",
			template: "pages/admin/postmaster_decision_filter.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Settings"] = map[string]interface{}{"Enabled": true, "ProviderID": 7, "TimeoutSeconds": 30}
				ctx["Threshold"] = "0.5"
				ctx["Sections"] = []map[string]interface{}{
					{"Key": "queue", "Enabled": true, "Instructions": "", "Rows": []map[string]interface{}{
						{"Name": "Raw", "Description": "Anything else", "Included": true},
						{"Name": "Retired", "Included": true, "Missing": true},
						{"Name": "Junk"},
					}},
					{"Key": "priority", "Rows": []map[string]interface{}{}},
					{"Key": "type", "Rows": []map[string]interface{}{{"Name": "Incident"}}},
				}
				ctx["Providers"] = []map[string]interface{}{{"ID": 3, "Name": "System One", "Model": "s1", "Active": true}}
				ctx["ProvidersAvailable"] = true
				ctx["ProviderMissing"] = true
				ctx["ConfigUnreadable"] = true
				ctx["MaxOptions"] = 26
				ctx["MaxTimeout"] = 120
				return ctx
			}(),
		},
		{
			name:     "admin/audit_log",
			template: "pages/admin/audit_log.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Settings"] = map[string]interface{}{"RetentionDays": 365, "RecordReadAccess": true}
				ctx["Categories"] = []string{"auth", "admin", "access", "system"}
				ctx["Outcomes"] = []string{"success", "failure", "denied"}
				ctx["MaxRetentionDays"] = 3650
				ctx["PageSize"] = 50
				ctx["TimeZone"] = "Europe/London"
				return ctx
			}(),
		},
		{
			name:     "admin/customer_user_groups",
			template: "pages/admin/customer_user_groups.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["CustomerUsers"] = []map[string]interface{}{sampleUser()}
				ctx["Groups"] = []map[string]interface{}{sampleGroup()}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/customer_user_group_edit",
			template: "pages/admin/customer_user_group_edit.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["CustomerUser"] = sampleUser()
				ctx["Groups"] = []map[string]interface{}{sampleGroup()}
				ctx["AssignedGroups"] = []int{1}
				ctx["PermissionTypes"] = []string{"ro", "rw", "move_into", "create", "note", "owner", "priority"}
				return ctx
			}(),
		},
		{
			name:     "admin/customer_user_group_by_group",
			template: "pages/admin/customer_user_group_by_group.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Group"] = sampleGroup()
				ctx["CustomerUsers"] = []map[string]interface{}{sampleUser()}
				ctx["AssignedCustomerUsers"] = []string{"testuser"}
				ctx["PermissionTypes"] = []string{"ro", "rw", "move_into", "create", "note", "owner", "priority"}
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_field_export",
			template: "pages/admin/dynamic_field_export.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Fields"] = []map[string]interface{}{sampleDynamicField()}
				return ctx
			}(),
		},
		{
			name:     "admin/dynamic_field_import",
			template: "pages/admin/dynamic_field_import.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/processes",
			template: "pages/admin/processes.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Processes"] = []map[string]interface{}{
					{
						"EntityID":        "Process-1",
						"Name":            "Sample Process",
						"StateEntityID":   "S1",
						"Description":     "Sample",
						"StartActivity":   "Activity-1",
						"ActivityCount":   2,
						"TransitionCount": 1,
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/process_import",
			template: "pages/admin/process_import.pongo2",
			ctx:      adminContext(),
		},
		{
			name:     "admin/process_pipeline",
			template: "pages/admin/process_pipeline.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Board"] = map[string]interface{}{
					"ProcessEntityID":   "Process-Test1",
					"ProcessName":       "Incident Triage",
					"StateEntityID":     "S1",
					"StateLabel":        "Active",
					"Description":       "Standard triage pipeline",
					"TotalTickets":      3,
					"CompletedTickets":  1,
					"CompletionPercent": 33,
					"Stages": []map[string]interface{}{
						{
							"EntityID":    "Activity-Stage1",
							"Name":        "Triage",
							"Order":       1,
							"IsTerminal":  false,
							"TicketCount": 2,
							"Tickets": []map[string]interface{}{
								{
									"TicketID":     101,
									"TicketNumber": "20261221001",
									"Title":        "Sample stage ticket",
									"StateName":    "open",
									"PriorityName": "3 normal",
									"OwnerLogin":   "admin",
									"ChangeTime":   "2026-12-21T10:00:00Z",
								},
							},
						},
						{
							"EntityID":    "Activity-Stage2",
							"Name":        "Done",
							"Order":       2,
							"IsTerminal":  true,
							"TicketCount": 1,
							"Tickets":     []map[string]interface{}{},
						},
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/process_sla",
			template: "pages/admin/process_sla.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Process"] = map[string]interface{}{
					"EntityID": "Process-Test1",
					"Name":     "Incident Triage",
				}
				ctx["Steps"] = []map[string]interface{}{
					{
						"ActivityEntityID": "Activity-Stage1",
						"ActivityName":     "Triage",
						"Order":            1,
						"IsTerminal":       false,
						"SLA": map[string]interface{}{
							"DeadlineMinutes": 30,
							"NotifyPercent":   80,
							"Calendar":        "",
							"SLAID":           0,
						},
					},
				}
				ctx["SLAs"] = []map[string]interface{}{
					{"ID": 1, "Name": "Gold SLA"},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/process_templates",
			template: "pages/admin/process_templates.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Processes"] = []map[string]interface{}{
					{"EntityID": "Process-Test1", "Name": "Incident Triage"},
				}
				ctx["Queues"] = []map[string]interface{}{{"ID": 1, "Name": "Postmaster"}}
				ctx["Priorities"] = []map[string]interface{}{{"ID": 3, "Name": "3 normal"}}
				ctx["Templates"] = []map[string]interface{}{
					{
						"EntityID":     "Template-Test1",
						"Name":         "Onboarding",
						"ProcessName":  "Incident Triage",
						"Description":  "Onboarding template",
						"Placeholders": []string{"employee"},
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/webhooks",
			template: "pages/admin/webhooks.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["EventLabels"] = []map[string]interface{}{
					{"Event": "ticket.created", "Key": "admin.webhooks.events.ticket_created"},
				}
				ctx["DefaultRetryCount"] = 3
				ctx["MaxRetryCount"] = 10
				ctx["DefaultTimeoutSeconds"] = 10
				ctx["MaxTimeoutSeconds"] = 60
				return ctx
			}(),
		},
		{
			name:     "admin/webservices",
			template: "pages/admin/webservices.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Webservices"] = []map[string]interface{}{
					{
						"ID":          1,
						"Name":        "TestWebservice",
						"Description": "Test webservice",
						"ValidID":     1,
					},
				}
				ctx["Search"] = ""
				return ctx
			}(),
		},
		{
			name:     "admin/webservice_form",
			template: "pages/admin/webservice_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Webservice"] = map[string]interface{}{
					"ID":          0,
					"Name":        "",
					"Description": "",
					"ValidID":     1,
				}
				ctx["ValidOptions"] = []map[string]interface{}{
					{"ID": 1, "Name": "valid"},
					{"ID": 2, "Name": "invalid"},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/webservice_history",
			template: "pages/admin/webservice_history.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Webservice"] = map[string]interface{}{
					"ID":   1,
					"Name": "TestWebservice",
				}
				ctx["History"] = []map[string]interface{}{
					{
						"ID":         1,
						"CreateTime": time.Now(),
						"CreateBy":   1,
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin/sessions",
			template: "pages/admin/sessions.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Sessions"] = []map[string]interface{}{
					{
						"SessionID":   "abc123def456",
						"UserID":      1,
						"UserLogin":   "admin",
						"UserType":    "User",
						"CreateTime":  time.Now().Add(-1 * time.Hour),
						"LastRequest": time.Now().Add(-5 * time.Minute),
						"RemoteAddr":  "192.168.1.100",
						"UserAgent":   "Mozilla/5.0 (Windows NT 10.0; Win64; x64)",
					},
				}
				ctx["SessionCount"] = 1
				return ctx
			}(),
		},
		{
			name:     "admin/system_maintenance",
			template: "pages/admin/system_maintenance.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["MaintenanceRecords"] = []map[string]interface{}{
					{
						"ID":               1,
						"StartDate":        time.Now().Add(1 * time.Hour).Unix(),
						"StopDate":         time.Now().Add(3 * time.Hour).Unix(),
						"Comments":         "Scheduled maintenance",
						"NotifyMessage":    "System will be down for maintenance",
						"LoginMessage":     "Please try again later",
						"ShowLoginMessage": 1,
						"ValidID":          1,
						"CreateTime":       time.Now(),
						"ChangeTime":       time.Now(),
					},
				}
				ctx["ActiveCount"] = 0
				ctx["UpcomingCount"] = 1
				ctx["TotalCount"] = 1
				return ctx
			}(),
		},
		{
			name:     "admin/system_maintenance_form",
			template: "pages/admin/system_maintenance_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["IsNew"] = true
				ctx["Maintenance"] = nil
				ctx["Sessions"] = []map[string]interface{}{}
				ctx["AgentCount"] = 0
				ctx["CustomerCount"] = 0
				return ctx
			}(),
		},
		{
			name:     "admin/plugins",
			template: "pages/admin/plugins.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				ctx["Plugins"] = []map[string]interface{}{}
				ctx["PluginsJSON"] = "[]"
				ctx["EnabledCount"] = 0
				ctx["DisabledCount"] = 0
				return ctx
			}(),
		},
		{
			name:     "admin/plugin_logs",
			template: "pages/admin/plugin_logs.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				return ctx
			}(),
		},
		{
			name:     "admin/plugin_uis",
			template: "pages/admin/plugin_uis.pongo2",
			ctx: func() pongo2.Context {
				ctx := adminContext()
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// AGENT TEMPLATE TESTS
// =============================================================================

func TestAllAgentTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "agent/queues",
			template: "pages/agent/queues.pongo2",
			ctx: func() pongo2.Context {
				ctx := agentContext()
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				return ctx
			}(),
		},
		{
			name:     "agent/tickets",
			template: "pages/agent/tickets.pongo2",
			ctx: func() pongo2.Context {
				ctx := agentContext()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["States"] = []map[string]interface{}{sampleState()}
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// CUSTOMER TEMPLATE TESTS
// =============================================================================

func TestAllCustomerTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "customer/company_info",
			template: "pages/customer/company_info.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Company"] = map[string]interface{}{
					"CustomerID": "CUST001", "Name": "Test Company", "Street": "123 Test St", "Zip": "12345",
					"City": "Test City", "Country": "USA", "URL": "https://example.com",
				}
				ctx["UserCount"] = 3
				return ctx
			}(),
		},
		{
			name:     "customer/company_users",
			template: "pages/customer/company_users.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Company"] = map[string]interface{}{"CustomerID": "CUST001", "Name": "Test Company"}
				ctx["Users"] = []map[string]interface{}{
					{"FullName": "Ann Example", "Title": "Dr.", "Email": "ann@example.com", "IsSelf": true},
					{"FullName": "Bob Example", "Title": "", "Email": "bob@example.com", "IsSelf": false},
				}
				return ctx
			}(),
		},
		{
			name:     "customer/company_info_no_company",
			template: "pages/customer/company_info.pongo2",
			ctx:      customerContext(),
		},
		{
			name:     "customer/dashboard",
			template: "pages/customer/dashboard.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Stats"] = map[string]interface{}{
					"OpenTickets":   2,
					"ClosedTickets": 5,
				}
				ctx["RecentTickets"] = []map[string]interface{}{sampleTicket()}
				return ctx
			}(),
		},
		{
			name:     "customer/login",
			template: "pages/customer/login.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Error"] = ""
				ctx["show_totp_form"] = true
				ctx["totp_enabled"] = true
				ctx["webauthn_enabled"] = false
				ctx["security_key_only"] = false
				return ctx
			}(),
		},
		{
			name:     "customer/login_2fa",
			template: "pages/customer/login_2fa.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Error"] = ""
				ctx["show_totp_form"] = true
				ctx["totp_enabled"] = true
				ctx["webauthn_enabled"] = false
				ctx["security_key_only"] = false
				return ctx
			}(),
		},
		{
			name:     "customer/new_ticket",
			template: "pages/customer/new_ticket.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				ctx["Types"] = []map[string]interface{}{sampleType()}
				ctx["DynamicFields"] = emptySlice()
				return ctx
			}(),
		},
		{
			name:     "customer/password_form",
			template: "pages/customer/password_form.pongo2",
			ctx:      customerContext(),
		},
		{
			name:     "customer/profile",
			template: "pages/customer/profile.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Profile"] = sampleUser()
				return ctx
			}(),
		},
		{
			name:     "customer/ticket_view",
			template: "pages/customer/ticket_view.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Ticket"] = sampleTicket()
				ctx["Articles"] = []map[string]interface{}{sampleArticle()}
				return ctx
			}(),
		},
		{
			name:     "customer/tickets",
			template: "pages/customer/tickets.pongo2",
			ctx: func() pongo2.Context {
				ctx := customerContext()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// DASHBOARD TEMPLATE TESTS
// =============================================================================

func TestAllDashboardTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "dashboard",
			template: "pages/dashboard.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["PluginWidgets"] = []map[string]interface{}{
					{"ID": "recent_tickets", "PluginName": "dashboard-core", "Title": "Recent Tickets", "HTML": "<ul></ul>", "GridW": 6, "GridH": 6},
					{"ID": "queue_status", "PluginName": "dashboard-core", "Title": "Queue Status", "Unavailable": true, "GridW": 6, "GridH": 4},
				}
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// DEV TEMPLATE TESTS
// =============================================================================

// Dev templates have been removed from the codebase

// =============================================================================
// QUEUE TEMPLATE TESTS
// =============================================================================

func TestAllQueueTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "queues",
			template: "pages/queues.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				return ctx
			}(),
		},
		{
			name:     "queues/detail",
			template: "pages/queues/detail.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Queue"] = sampleQueue()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				return ctx
			}(),
		},
		{
			name:     "queues/list",
			template: "pages/queues/list.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// TICKET TEMPLATE TESTS
// =============================================================================

func TestAllTicketTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "ticket_detail",
			template: "pages/ticket_detail.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Ticket"] = sampleTicket()
				ctx["Articles"] = []map[string]interface{}{sampleArticle()}
				ctx["Attachments"] = emptySlice()
				return ctx
			}(),
		},
		{
			name:     "tickets",
			template: "pages/tickets.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				return ctx
			}(),
		},
		{
			name:     "tickets/detail",
			template: "pages/tickets/detail.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Ticket"] = sampleTicket()
				ctx["TicketID"] = 123
				ctx["Articles"] = []map[string]interface{}{sampleArticle()}
				ctx["DynamicFields"] = emptySlice()
				ctx["ArticleTypes"] = []map[string]interface{}{{"ID": 1, "Name": "note-internal"}}
				ctx["Queues"] = []map[string]interface{}{sampleQueue()}
				ctx["States"] = []map[string]interface{}{sampleState()}
				ctx["Priorities"] = []map[string]interface{}{samplePriority()}
				ctx["CanEdit"] = true
				return ctx
			}(),
		},
		{
			name:     "tickets/list",
			template: "pages/tickets/list.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Tickets"] = []map[string]interface{}{sampleTicket()}
				return ctx
			}(),
		},
		{
			name:     "tickets/new",
			template: "pages/tickets/new.pongo2",
			ctx: func() pongo2.Context {
				ctx := ticketContext()
				ctx["Types"] = []map[string]interface{}{sampleType()}
				ctx["Services"] = emptySlice()
				ctx["DynamicFields"] = emptySlice()
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// MISC TEMPLATE TESTS
// =============================================================================

func TestAllMiscTemplatesRender(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	tests := []struct {
		name     string
		template string
		ctx      pongo2.Context
	}{
		{
			name:     "error",
			template: "pages/error.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Error"] = "Something went wrong"
				ctx["StatusCode"] = 500
				return ctx
			}(),
		},
		{
			name:     "login",
			template: "pages/login.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Error"] = ""
				return ctx
			}(),
		},
		{
			name:     "login_2fa",
			template: "pages/login_2fa.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Error"] = ""
				return ctx
			}(),
		},
		{
			name:     "password_form",
			template: "pages/password_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Policy"] = map[string]interface{}{
					"PasswordMinSize":                   8,
					"PasswordMin2Lower2UpperCharacters": false,
					"PasswordNeedDigit":                 true,
					"PasswordMin2Characters":            false,
					"PasswordRegExp":                    "",
					"HasRequirements":                   true,
				}
				ctx["User"] = sampleUser()
				return ctx
			}(),
		},
		{
			name:     "profile",
			template: "pages/profile.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Profile"] = sampleUser()
				return ctx
			}(),
		},
		{
			name:     "forgot_password",
			template: "pages/forgot_password.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Portal"] = selfServicePortal()
				ctx["Error"] = "Enter your username or email address."
				ctx["Identifier"] = "agent.smith"
				return ctx
			}(),
		},
		{
			name:     "reset_password",
			template: "pages/reset_password.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Portal"] = selfServicePortal()
				ctx["Action"] = "/reset-password"
				ctx["Mode"] = "reset"
				ctx["RetryURL"] = "/forgot-password"
				ctx["Token"] = "0123abcd"
				ctx["Requirements"] = []string{"Minimum 8 characters"}
				return ctx
			}(),
		},
		{
			name:     "customer/register",
			template: "pages/customer/register.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Portal"] = selfServicePortal()
				ctx["FirstName"] = "Ada"
				return ctx
			}(),
		},
		{
			name:     "settings_api_tokens",
			template: "pages/settings/api_tokens.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Tokens"] = []map[string]interface{}{}
				return ctx
			}(),
		},
		{
			name:     "plugin_wrapper",
			template: "pages/plugin_wrapper.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["PluginTitle"] = "Test Plugin"
				ctx["PluginHTML"] = "<p>Plugin content</p>"
				return ctx
			}(),
		},
		{
			name:     "admin_customer_users_import",
			template: "pages/admin/customer_users_import.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["Title"] = "Import Customer Users"
				return ctx
			}(),
		},
		{
			name:     "admin_custom_fields",
			template: "pages/admin/custom_fields.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["EntityTypes"] = []string{"ticket", "customer_user", "company"}
				ctx["FieldTypes"] = []string{"text", "textarea", "select"}
				ctx["FieldsGrouped"] = map[string]interface{}{
					"ticket": []map[string]interface{}{
						{
							"ID":        1,
							"Name":      "customer_tier",
							"Label":     "Customer Tier",
							"FieldType": "text",
							"OwnerType": "admin",
							"Section":   "custom",
							"Required":  false,
							"IsActive":  true,
						},
					},
				}
				return ctx
			}(),
		},
		{
			name:     "admin_custom_field_form_new",
			template: "pages/admin/custom_field_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["IsNew"] = true
				ctx["ReadOnly"] = false
				ctx["EntityTypes"] = []string{"ticket", "customer_user", "company"}
				ctx["FieldTypes"] = []string{"text", "textarea", "select"}
				return ctx
			}(),
		},
		{
			name:     "admin_custom_field_form_edit",
			template: "pages/admin/custom_field_form.pongo2",
			ctx: func() pongo2.Context {
				ctx := baseContext()
				ctx["IsNew"] = false
				ctx["ReadOnly"] = false
				ctx["EntityTypes"] = []string{"ticket", "customer_user", "company"}
				ctx["FieldTypes"] = []string{"text", "textarea", "select"}
				ctx["Field"] = map[string]interface{}{
					"ID":         1,
					"Name":       "customer_tier",
					"Label":      "Customer Tier",
					"EntityType": "ticket",
					"FieldType":  "text",
					"Section":    "custom",
					"FieldOrder": 1,
					"Required":   false,
					"ValidID":    1,
				}
				return ctx
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// RenderAndValidate renders the template and validates HTML structure
			html := helper.RenderAndValidate(t, tt.template, tt.ctx)
			require.NotEmpty(t, html, "Template %s should produce output", tt.template)
		})
	}
}

// =============================================================================
// 100% COVERAGE ENFORCEMENT TEST
// =============================================================================

// TestAllPageTemplatesHaveCoverage ensures every page template is tested.
func TestAllPageTemplatesHaveCoverage(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	// Walk templates directory and collect all page templates
	var allTemplates []string
	err := filepath.Walk(helper.TemplateDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() || !strings.HasSuffix(path, ".pongo2") {
			return nil
		}

		relPath, _ := filepath.Rel(helper.TemplateDir, path)

		// Only check page templates
		if strings.HasPrefix(relPath, "pages/") {
			allTemplates = append(allTemplates, relPath)
		}

		return nil
	})
	require.NoError(t, err)

	// Check each template is in our coverage map
	var missing []string
	for _, tmpl := range allTemplates {
		if !AllPageTemplates[tmpl] {
			missing = append(missing, tmpl)
		}
	}

	if len(missing) > 0 {
		t.Errorf("The following page templates are missing from AllPageTemplates map and need render tests:\n%s",
			strings.Join(missing, "\n"))
	}

	// Also check for stale entries in the map (templates that no longer exist)
	var stale []string
	for tmpl := range AllPageTemplates {
		fullPath := filepath.Join(helper.TemplateDir, tmpl)
		if _, err := os.Stat(fullPath); os.IsNotExist(err) {
			stale = append(stale, tmpl)
		}
	}

	if len(stale) > 0 {
		t.Errorf("The following entries in AllPageTemplates map reference non-existent templates:\n%s",
			strings.Join(stale, "\n"))
	}
}

// =============================================================================
// DYNAMIC TEMPLATE RENDER TEST
// =============================================================================

// universalContext creates a rich context with all common variables that templates might need.
// This allows templates to render without errors even if they access various context variables.
func universalContext() pongo2.Context {
	now := time.Now()
	ctx := pongo2.Context{
		// Base context
		"t":           func(key string, args ...interface{}) string { return key },
		"CurrentYear": now.Year(),
		"Config":      map[string]interface{}{"AppName": "GoatFlow", "Maintenance": map[string]interface{}{"DefaultLoginMessage": ""}},
		"Labels":      map[string]string{}, // Empty map, pongo2 will return empty string for missing keys

		// User context
		"User": map[string]interface{}{
			"ID": 1, "Username": "admin", "Login": "admin", "IsAdmin": true,
			"FirstName": "Admin", "LastName": "User", "Email": "admin@example.com",
		},
		"Customer": map[string]interface{}{
			"ID": 1, "Email": "customer@example.com", "FirstName": "Customer", "LastName": "User",
		},
		"CurrentSessionID": "session123",

		// Common form flags
		"IsNew":  true,
		"Error":  "",
		"Errors": map[string]string{},
		"Search": "",
		"Status": "",

		// Common list/table data (empty slices)
		"Tickets":            []map[string]interface{}{},
		"Articles":           []map[string]interface{}{},
		"Queues":             []map[string]interface{}{},
		"States":             []map[string]interface{}{},
		"Priorities":         []map[string]interface{}{},
		"Types":              []map[string]interface{}{},
		"Services":           []map[string]interface{}{},
		"Users":              []map[string]interface{}{},
		"Groups":             []map[string]interface{}{},
		"Roles":              []map[string]interface{}{},
		"Companies":          []map[string]interface{}{},
		"CustomerUsers":      []map[string]interface{}{},
		"DynamicFields":      []map[string]interface{}{},
		"Attachments":        []map[string]interface{}{},
		"Templates":          []map[string]interface{}{},
		"Signatures":         []map[string]interface{}{},
		"SLAs":               []map[string]interface{}{},
		"Emails":             []map[string]interface{}{},
		"Sessions":           []map[string]interface{}{},
		"MaintenanceRecords": []map[string]interface{}{},
		"Lookups":            []map[string]interface{}{},
		"ACLs":               []map[string]interface{}{},
		"GenericAgents":      []map[string]interface{}{},
		"Webservices":        []map[string]interface{}{},
		"NotificationEvents": []map[string]interface{}{},
		"PostmasterFilters":  []map[string]interface{}{},
		"KBArticles":         []map[string]interface{}{},
		"Permissions":        []map[string]interface{}{},
		"Members":            []map[string]interface{}{},
		"FieldTypes":         []string{"Text", "Textarea", "Dropdown"},
		"ValidOptions":       []map[string]interface{}{{"ID": 1, "Name": "valid"}, {"ID": 2, "Name": "invalid"}},
		"ArticleTypes":       []map[string]interface{}{{"ID": 1, "Name": "note-internal"}},

		// Counts
		"TotalCount":    0,
		"ActiveCount":   0,
		"UpcomingCount": 0,
		"SessionCount":  0,
		"AgentCount":    0,
		"CustomerCount": 0,
		"MemberCount":   0,
		"TicketCount":   0,

		// Common single-object contexts (nil-safe)
		"Ticket":       nil,
		"Maintenance":  nil,
		"Company":      nil,
		"Group":        nil,
		"Role":         nil,
		"Queue":        nil,
		"Priority":     nil,
		"State":        nil,
		"Type":         nil,
		"Service":      nil,
		"SLA":          nil,
		"Field":        nil,
		"Attachment":   nil,
		"Template":     nil,
		"Signature":    nil,
		"Webservice":   nil,
		"Filter":       nil,
		"Notification": nil,
		"ACL":          nil,
		"GenericAgent": nil,
		"Event":        nil,
		"Settings":     map[string]interface{}{},
		"Stats":        map[string]interface{}{"pending": 0, "failed": 0},

		// Boolean flags
		"CanEdit":           true,
		"CanDelete":         true,
		"ShowLoginMessage":  false,
		"AllowRegistration": true,
		"RequireApproval":   false,
	}
	return ctx
}

// TestAllTemplatesRenderDynamically discovers all page templates and attempts to render them
// with a universal context. This catches basic rendering errors without needing per-template test entries.
func TestAllTemplatesRenderDynamically(t *testing.T) {
	t.Parallel()
	helper := NewTemplateTestHelper(t)

	// Walk templates directory and collect all page templates
	var allTemplates []string
	err := filepath.Walk(helper.TemplateDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() || !strings.HasSuffix(path, ".pongo2") {
			return nil
		}

		relPath, _ := filepath.Rel(helper.TemplateDir, path)

		// Only check page templates (skip partials and layouts)
		if strings.HasPrefix(relPath, "pages/") {
			allTemplates = append(allTemplates, relPath)
		}

		return nil
	})
	require.NoError(t, err)

	// Create universal context once
	ctx := universalContext()

	// Test each template
	for _, tmpl := range allTemplates {
		t.Run(tmpl, func(t *testing.T) {
			html, err := helper.RenderTemplate(tmpl, ctx)
			if err != nil {
				t.Errorf("Template %s failed to render: %v", tmpl, err)
				return
			}
			if html == "" {
				t.Errorf("Template %s rendered empty output", tmpl)
			}
		})
	}
}
