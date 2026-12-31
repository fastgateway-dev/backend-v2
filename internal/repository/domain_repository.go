package repository

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// DomainRepository handles domain database operations
type DomainRepository struct {
	db *gorm.DB
}

// NewDomainRepository creates a new domain repository
func NewDomainRepository(db *gorm.DB) *DomainRepository {
	return &DomainRepository{db: db}
}

// Create creates a new domain
func (r *DomainRepository) Create(domain *models.Domain) error {
	return r.db.Create(domain).Error
}

// GetByID gets a domain by ID
func (r *DomainRepository) GetByID(id uuid.UUID) (*models.Domain, error) {
	var domain models.Domain
	err := r.db.Where("id = ?", id).First(&domain).Error
	if err != nil {
		return nil, err
	}

	// Get route count
	var routeCount int64
	r.db.Model(&models.Route{}).Where("domain_id = ?", id).Count(&routeCount)
	domain.RouteCount = int(routeCount)

	return &domain, nil
}

// GetByIDs gets multiple domains by their IDs
func (r *DomainRepository) GetByIDs(ids []uuid.UUID) ([]models.Domain, error) {
	var domains []models.Domain
	if len(ids) == 0 {
		return domains, nil
	}
	err := r.db.Where("id IN ?", ids).Find(&domains).Error
	return domains, err
}

// ListByProjectID lists domains in a project with pagination
// search filters by hostname (case-insensitive partial match)
// status filters by domain status (pending, active, error)
func (r *DomainRepository) ListByProjectID(projectID uuid.UUID, page, limit int, search string, status string, labels map[string]string) ([]models.Domain, int64, error) {
	var domains []models.Domain
	var total int64

	query := r.db.Model(&models.Domain{}).Where("project_id = ?", projectID)

	// Apply search filter (hostname)
	if search != "" {
		searchPattern := "%" + search + "%"
		query = query.Where("LOWER(hostname) LIKE LOWER(?)", searchPattern)
	}

	// Apply status filter
	if status != "" {
		query = query.Where("status = ?", status)
	}

	if len(labels) > 0 {
		labelsJSON, err := json.Marshal(labels)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to marshal labels filter: %w", err)
		}
		query = query.Where("labels @> ?", string(labelsJSON))
	}

	err := query.Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * limit
	err = query.Offset(offset).Limit(limit).Order("hostname ASC").Find(&domains).Error
	if err != nil {
		return nil, 0, err
	}

	// Get route counts
	for i := range domains {
		var routeCount int64
		r.db.Model(&models.Route{}).Where("domain_id = ?", domains[i].ID).Count(&routeCount)
		domains[i].RouteCount = int(routeCount)
	}

	return domains, total, nil
}

// Update updates a domain
func (r *DomainRepository) Update(domain *models.Domain) error {
	return r.db.Save(domain).Error
}

// Delete deletes a domain
func (r *DomainRepository) Delete(id uuid.UUID) error {
	return r.db.Delete(&models.Domain{}, "id = ?", id).Error
}

// ExistsByHostname checks if a domain with the given hostname exists in the project
func (r *DomainRepository) ExistsByHostname(projectID uuid.UUID, hostname string) (bool, error) {
	var count int64
	err := r.db.Model(&models.Domain{}).
		Where("project_id = ? AND hostname = ?", projectID, hostname).
		Count(&count).Error
	return count > 0, err
}

// ListByTemplateID lists domains using a specific domain template
func (r *DomainRepository) ListByTemplateID(templateID uuid.UUID) ([]models.Domain, error) {
	var domains []models.Domain
	err := r.db.Where("domain_template_id = ?", templateID).Find(&domains).Error
	return domains, err
}

// UsedPortsByTemplate returns the listener ports of every domain on the given
// gateway template: the port of each template hostname-routed listener the
// domain binds (Domain.BoundListeners), as TCP-transport (HTTP/HTTPS/TLS
// listeners run over TCP). It is the domain half of the merged-Gateways
// port-collision scope.
func (r *DomainRepository) UsedPortsByTemplate(templateID uuid.UUID) ([]PortUse, error) {
	var tmpl models.DomainTemplate
	if err := r.db.Select("id", "listeners").First(&tmpl, "id = ?", templateID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []PortUse{}, nil
		}
		return nil, err
	}
	portByName := make(map[string]int)
	for _, l := range tmpl.Listeners.HostnameRouted() {
		portByName[l.Name] = l.Port
	}

	var domains []models.Domain
	if err := r.db.Select("id", "bound_listeners").
		Where("domain_template_id = ?", templateID).Find(&domains).Error; err != nil {
		return nil, err
	}
	uses := make([]PortUse, 0, len(domains)*2)
	for _, d := range domains {
		for _, name := range d.BoundListeners {
			if port, ok := portByName[name]; ok {
				uses = append(uses, PortUse{Transport: "TCP", Port: port})
			}
		}
	}
	return uses, nil
}

// DomainPortOwner is one hostname-routed listener port a domain binds on its
// gateway template, with the domain that binds it. Transport is always "TCP"
// (HTTP/HTTPS/TLS listeners run over TCP).
type DomainPortOwner struct {
	Transport  string
	Port       int
	DomainID   uuid.UUID
	DomainName string
}

// PortOwnersByTemplate is UsedPortsByTemplate with owners: the port of each
// template hostname-routed listener every domain on the template binds,
// ordered by domain name. It resolves listeners exactly as
// UsedPortsByTemplate does, so the two can never disagree.
func (r *DomainRepository) PortOwnersByTemplate(templateID uuid.UUID) ([]DomainPortOwner, error) {
	var tmpl models.DomainTemplate
	if err := r.db.Select("id", "listeners").First(&tmpl, "id = ?", templateID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []DomainPortOwner{}, nil
		}
		return nil, err
	}
	portByName := make(map[string]int)
	for _, l := range tmpl.Listeners.HostnameRouted() {
		portByName[l.Name] = l.Port
	}

	var domains []models.Domain
	if err := r.db.Select("id", "name", "bound_listeners").
		Where("domain_template_id = ?", templateID).Order("name ASC").Find(&domains).Error; err != nil {
		return nil, err
	}
	owners := make([]DomainPortOwner, 0, len(domains)*2)
	for _, d := range domains {
		for _, name := range d.BoundListeners {
			if port, ok := portByName[name]; ok {
				owners = append(owners, DomainPortOwner{Transport: "TCP", Port: port, DomainID: d.ID, DomainName: d.Name})
			}
		}
	}
	return owners, nil
}

// CountByProjectID returns the number of domains in a project
func (r *DomainRepository) CountByProjectID(projectID uuid.UUID) (int, error) {
	var count int64
	if err := r.db.Model(&models.Domain{}).Where("project_id = ?", projectID).Count(&count).Error; err != nil {
		return 0, err
	}
	return int(count), nil
}

// CountRoutes returns the number of routes in a domain
func (r *DomainRepository) CountRoutes(domainID uuid.UUID) (int64, error) {
	var count int64
	if err := r.db.Model(&models.Route{}).Where("domain_id = ?", domainID).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// ListByManagedCertificateID lists all domains using a specific managed certificate
func (r *DomainRepository) ListByManagedCertificateID(certID uuid.UUID) ([]models.Domain, error) {
	var domains []models.Domain
	if err := r.db.Where("managed_certificate_id = ?", certID).Find(&domains).Error; err != nil {
		return nil, err
	}
	return domains, nil
}

// ListByManagedCertificateIDs lists all domains whose managed_certificate_id
// is in certIDs, in a single query. Used to avoid an N+1 when enriching a
// page of certificates. Returns nil, nil for an empty input without querying.
func (r *DomainRepository) ListByManagedCertificateIDs(certIDs []uuid.UUID) ([]models.Domain, error) {
	if len(certIDs) == 0 {
		return nil, nil
	}
	var domains []models.Domain
	if err := r.db.Where("managed_certificate_id IN ?", certIDs).Find(&domains).Error; err != nil {
		return nil, err
	}
	return domains, nil
}
