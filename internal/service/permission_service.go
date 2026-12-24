package service

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/repository"
)

// PermissionService handles business logic for permissions.
type PermissionService struct {
	permRepo  *repository.PermissionRepository
	userRepo  *repository.UserRepository
	groupRepo *repository.GroupSQLRepository
}

// NewPermissionService creates a new permission service.
func NewPermissionService(db *sql.DB) *PermissionService {
	return &PermissionService{
		permRepo:  repository.NewPermissionRepository(db),
		userRepo:  repository.NewUserRepository(db),
		groupRepo: repository.NewGroupRepository(db),
	}
}

// PermissionMatrix represents a user's permissions across all groups.
type PermissionMatrix struct {
	User   *models.User
	Groups []*GroupPermissions
}

// GroupPermissions represents permissions for a single group.
type GroupPermissions struct {
	Group       *models.Group
	Permissions map[string]bool
}

// GetUserPermissionMatrix gets complete permission matrix for a user.
func (s *PermissionService) GetUserPermissionMatrix(userID uint) (*PermissionMatrix, error) {
	// Get user
	user, err := s.userRepo.GetByID(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	// Get all groups
	groups, err := s.groupRepo.List()
	if err != nil {
		return nil, fmt.Errorf("failed to get groups: %w", err)
	}

	matrix := &PermissionMatrix{
		User:   user,
		Groups: make([]*GroupPermissions, 0, len(groups)),
	}

	// One query for all of the user's grants, instead of one per group.
	byGroup, err := s.permRepo.GetUserPermissions(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user permissions: %w", err)
	}

	for _, group := range groups {
		// Convert group.ID to uint; string IDs (LDAP groups) and negative
		// ids are not group table rows.
		var groupID uint
		switch v := group.ID.(type) {
		case int:
			if v < 0 {
				continue
			}
			groupID = uint(v)
		case uint:
			groupID = v
		case int64:
			if v < 0 {
				continue
			}
			groupID = uint(v)
		default:
			continue
		}

		perms := emptyPermissionMatrix()
		for _, key := range byGroup[groupID] {
			perms[key] = true
		}

		matrix.Groups = append(matrix.Groups, &GroupPermissions{
			Group:       group,
			Permissions: perms,
		})
	}

	return matrix, nil
}

func emptyPermissionMatrix() map[string]bool {
	perms := make(map[string]bool)
	for _, key := range []string{"ro", "move_into", "create", "note", "owner", "priority", "rw"} {
		perms[key] = false
	}
	return perms
}

// UpdateUserPermissions updates all permissions for a user, recording the
// grantee as actor. Callers that know the real actor must use
// UpdateUserPermissionsBy instead.
func (s *PermissionService) UpdateUserPermissions(userID uint, permissions map[uint]map[string]bool) error {
	return s.UpdateUserPermissionsBy(userID, permissions, userID)
}

// UpdateUserPermissionsBy is UpdateUserPermissions with the real actor
// recorded in the group_user audit columns.
func (s *PermissionService) UpdateUserPermissionsBy(userID uint, permissions map[uint]map[string]bool, actorID uint) error {
	// Validate user exists
	_, err := s.userRepo.GetByID(userID)
	if err != nil {
		return fmt.Errorf("user not found: %w", err)
	}

	// Validate every group in one query instead of one GetByID per group.
	groups, err := s.groupRepo.List()
	if err != nil {
		return fmt.Errorf("failed to list groups: %w", err)
	}
	validGroups := make(map[uint]bool, len(groups))
	for _, g := range groups {
		switch v := g.ID.(type) {
		case int:
			if v >= 0 {
				validGroups[uint(v)] = true
			}
		case uint:
			validGroups[v] = true
		case int64:
			if v >= 0 {
				validGroups[uint(v)] = true
			}
		}
	}

	for groupID, perms := range permissions {
		if !validGroups[groupID] {
			return fmt.Errorf("group %d not found", groupID)
		}

		// Apply permission rules
		perms = s.applyPermissionRules(perms)

		if err := s.permRepo.SetUserGroupMatrix(userID, groupID, perms, actorID); err != nil {
			return fmt.Errorf("failed to update permissions for group %d: %w", groupID, err)
		}
	}

	return nil
}

// applyPermissionRules applies business rules to permissions.
func (s *PermissionService) applyPermissionRules(perms map[string]bool) map[string]bool {
	// If RW is set, all other permissions should be true
	if perms["rw"] {
		perms["ro"] = true
		perms["move_into"] = true
		perms["create"] = true
		perms["note"] = true
		perms["owner"] = true
		perms["priority"] = true
	}

	// If user can create, they should also be able to read
	if perms["create"] {
		perms["ro"] = true
	}

	// If user can be owner, they need read access
	if perms["owner"] {
		perms["ro"] = true
	}

	return perms
}

// GroupUserMatrix represents permissions for all users in a group.
type GroupUserMatrix struct {
	Group *models.Group
	Users []*UserPermissions
}

// UserPermissions represents a user's permissions in a group.
type UserPermissions struct {
	User        *models.User
	Permissions map[string]bool
}

// GetGroupPermissionMatrix gets all users and their permissions for a group.
func (s *PermissionService) GetGroupPermissionMatrix(groupID uint) (*GroupUserMatrix, error) {
	// Get group
	group, err := s.groupRepo.GetByID(groupID)
	if err != nil {
		return nil, fmt.Errorf("failed to get group: %w", err)
	}

	// Get all users
	users, err := s.userRepo.List()
	if err != nil {
		return nil, fmt.Errorf("failed to get users: %w", err)
	}

	matrix := &GroupUserMatrix{
		Group: group,
		Users: make([]*UserPermissions, 0, len(users)),
	}

	// One query for all grants in the group, instead of one per user.
	byUser, err := s.permRepo.GetGroupPermissions(groupID)
	if err != nil {
		return nil, fmt.Errorf("failed to get group permissions: %w", err)
	}

	for _, user := range users {
		perms := emptyPermissionMatrix()
		for _, key := range byUser[user.ID] {
			perms[key] = true
		}

		// Only include users with at least one permission
		hasPermission := len(byUser[user.ID]) > 0

		if hasPermission || user.ID == 1 { // Always show admin user
			matrix.Users = append(matrix.Users, &UserPermissions{
				User:        user,
				Permissions: perms,
			})
		}
	}

	return matrix, nil
}

// ErrCloneSameUser is returned when the clone source and target are the same user.
var ErrCloneSameUser = errors.New("source and target user must differ")

// CloneUserPermissions replaces all group permissions of targetUserID with a
// copy of sourceUserID's. actorID is recorded in the audit columns. A missing
// source or target yields repository.ErrPermissionUserNotFound.
func (s *PermissionService) CloneUserPermissions(sourceUserID, targetUserID, actorID uint) error {
	if sourceUserID == targetUserID {
		return ErrCloneSameUser
	}
	if err := s.permRepo.ReplaceUserPermissionsFrom(sourceUserID, targetUserID, actorID); err != nil {
		return fmt.Errorf("failed to clone permissions: %w", err)
	}
	return nil
}

// RemoveAllUserPermissions removes all permissions for a user in one DELETE.
func (s *PermissionService) RemoveAllUserPermissions(userID uint) error {
	if err := s.permRepo.DeleteAllForUser(userID); err != nil {
		return fmt.Errorf("failed to remove all permissions for user %d: %w", userID, err)
	}
	return nil
}

// ValidatePermissions checks if a user has specific permissions for a group.
func (s *PermissionService) ValidatePermissions(userID, groupID uint, requiredPerms []string) (bool, error) {
	perms, err := s.permRepo.GetUserGroupMatrix(userID, groupID)
	if err != nil {
		return false, fmt.Errorf("failed to get permissions: %w", err)
	}

	// Check if user has all required permissions
	for _, reqPerm := range requiredPerms {
		if !perms[reqPerm] {
			return false, nil
		}
	}

	return true, nil
}

// GetEffectivePermissions calculates effective permissions considering inheritance.
func (s *PermissionService) GetEffectivePermissions(userID, groupID uint) (map[string]bool, error) {
	perms, err := s.permRepo.GetUserGroupMatrix(userID, groupID)
	if err != nil {
		return nil, fmt.Errorf("failed to get permissions: %w", err)
	}

	// Apply permission rules to get effective permissions
	return s.applyPermissionRules(perms), nil
}
