package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ---------------------------------------------------------------------------
// Scheduled dashboard reports
// ---------------------------------------------------------------------------
//
// A report renders one or more dashboard tabs on a schedule and emails them,
// or, with no recipients, only renders them to warm the dashboard cache. It is
// served by /api/v2/{org_id}/reports, in the open-source and the Enterprise
// editions alike.
//
// The create answers only "Report saved", with no ID: the report is found
// afterwards by its name, which the server keeps unique within a folder on
// create. A GET by ID returns the report without its folder, which only the
// list carries.

// ReportFrequencyAPI is how often a report runs. Field names are snake_case.
type ReportFrequencyAPI struct {
	Interval  int64  `json:"interval"`
	Cron      string `json:"cron"`
	Type      string `json:"type"`
	AlignTime bool   `json:"align_time"`
}

// ReportDashboardVariableAPI is a dashboard variable value a report sets.
type ReportDashboardVariableAPI struct {
	Key   string  `json:"key"`
	Value string  `json:"value"`
	ID    *string `json:"id,omitempty"`
}

// ReportTimerangeAPI is the period of data a report renders. A relative range
// carries period, an absolute one from and to, in microseconds.
type ReportTimerangeAPI struct {
	Type   string `json:"type"`
	Period string `json:"period"`
	From   int64  `json:"from"`
	To     int64  `json:"to"`
}

// ReportAttachmentDimensionsAPI is the browser viewport used for a capture.
type ReportAttachmentDimensionsAPI struct {
	Width  int64 `json:"width"`
	Height int64 `json:"height"`
}

// ReportDashboardAPI is one dashboard a report renders.
type ReportDashboardAPI struct {
	Dashboard            string                         `json:"dashboard"`
	Folder               string                         `json:"folder"`
	Tabs                 []string                       `json:"tabs"`
	Variables            []ReportDashboardVariableAPI   `json:"variables"`
	Timerange            ReportTimerangeAPI             `json:"timerange"`
	ReportType           string                         `json:"report_type"`
	EmailAttachmentType  string                         `json:"email_attachment_type"`
	AttachmentDimensions *ReportAttachmentDimensionsAPI `json:"attachment_dimensions,omitempty"`
}

// ReportDestinationAPI is one recipient, serialized as {"email": "..."}.
type ReportDestinationAPI struct {
	Email string `json:"email"`
}

// ReportAPI is a report as the server stores it, and the body of a create or
// an update. The top level is camelCase on the wire; the nested objects are
// snake_case.
type ReportAPI struct {
	Name           string                 `json:"name"`
	Title          string                 `json:"title"`
	OrgID          string                 `json:"orgId"`
	Frequency      ReportFrequencyAPI     `json:"frequency"`
	Start          int64                  `json:"start"`
	Dashboards     []ReportDashboardAPI   `json:"dashboards"`
	Destinations   []ReportDestinationAPI `json:"destinations"`
	Description    string                 `json:"description"`
	Message        string                 `json:"message"`
	Enabled        bool                   `json:"enabled"`
	ImagePreview   bool                   `json:"imagePreview"`
	Timezone       string                 `json:"timezone"`
	TimezoneOffset int64                  `json:"timezoneOffset"`

	// Read only: the server sets the owner on create and keeps it on update.
	Owner string `json:"owner,omitempty"`
}

// reportListItemAPI is a row of the report list: one per report and dashboard.
type reportListItemAPI struct {
	ReportID  string `json:"report_id"`
	FolderID  string `json:"folder_id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"created_at"`
}

func reportsPath(orgID string) string {
	return fmt.Sprintf("/api/v2/%s/reports", pathEscape(orgID))
}

func reportPath(orgID, id string) string {
	return reportsPath(orgID) + "/" + pathEscape(id)
}

// isReportNotFound reports the 404 "Report not found" of a missing report.
func isReportNotFound(err error) bool {
	return isNotFound(err) && strings.Contains(strings.ToLower(err.Error()), "report not found")
}

// reportErrorDiag turns a report API error into a diagnostic that names what
// to change, for the refusals whose server message does not.
func reportErrorDiag(action string, err error) (string, string) {
	summary := "Error " + action + " report"
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return summary, err.Error()
	}
	body := apiErr.Body
	switch {
	case strings.Contains(body, "Report folder not found"):
		return summary + ": folder not found",
			"OpenObserve has no reports folder with the given `folder_id` in this organization. Use the " +
				"`folder_id` of an `openobserve_folder` with `folder_type = \"reports\"`, or `default`.\n\n" + err.Error()
	case strings.Contains(body, "Dashboard not found"):
		return summary + ": dashboard not found",
			"A `dashboard` block names a dashboard that is not in the given dashboard folder. Set `dashboard_id` " +
				"and `folder_id` to an `openobserve_dashboard`'s `dashboard_id` and `folder_id`.\n\n" + err.Error()
	case strings.Contains(body, "Some dashboards/tabs not found"):
		return summary + ": dashboard tab not found",
			"The first entry of a `dashboard` block's `tabs` is not a tab ID of that dashboard, or the dashboard " +
				"cannot be read. Use a `tabId` from the dashboard's JSON.\n\n" + err.Error()
	case strings.Contains(body, "SMTP configuration not enabled"):
		return summary + ": SMTP is not configured on the server",
			"The server renders reports itself (ZO_REPORT_SERVER_URL is empty) and has no SMTP to email them. " +
				"Enable SMTP on the server (ZO_SMTP_ENABLED=true and the ZO_SMTP_* settings), point " +
				"ZO_REPORT_SERVER_URL at a report server, or remove `emails` to create a cache-only report.\n\n" +
				err.Error()
	case strings.Contains(body, "Chrome not enabled"):
		return summary + ": Chrome is not configured on the server",
			"The server renders reports itself (ZO_REPORT_SERVER_URL is empty), which needs a headless " +
				"Chrome. Set ZO_CHROME_ENABLED=true and ZO_CHROME_PATH on the server, or point " +
				"ZO_REPORT_SERVER_URL at a report server.\n\n" + err.Error()
	case strings.Contains(body, "Report username and password ENVs not set"):
		return summary + ": report user is not configured on the server",
			"The server renders reports itself (ZO_REPORT_SERVER_URL is empty), and logs in to render them as " +
				"the report user. Set ZO_REPORT_USER_NAME and ZO_REPORT_USER_PASSWORD on the server, or point " +
				"ZO_REPORT_SERVER_URL at a report server.\n\n" + err.Error()
	case strings.Contains(body, "Report already exists"):
		return summary + ": name already used",
			"Another report in this folder has the same name. Report names are unique within a folder: " +
				"choose another `name`, or import the existing report.\n\n" + err.Error()
	case apiErr.StatusCode == http.StatusForbidden:
		return summary + ": permission denied",
			"OpenObserve answered 403. The provider's user needs permission on reports, write access to the " +
				"report folder, and read access to the dashboards the report renders.\n\n" + err.Error()
	}
	return summary, err.Error()
}

// CreateReport creates a report in a folder. The server returns no ID.
func (c *Client) CreateReport(ctx context.Context, orgID, folderID string, req ReportAPI) error {
	return c.do(ctx, http.MethodPost, reportsPath(orgID)+"?folder="+url.QueryEscape(folderID), req)
}

// listReports lists the reports of a folder, or of every folder when folderID
// is empty, whose names contain nameSubstring, if given.
func (c *Client) listReports(ctx context.Context, orgID, folderID, nameSubstring string) ([]reportListItemAPI, error) {
	q := url.Values{}
	if folderID != "" {
		q.Set("folder", folderID)
	}
	if nameSubstring != "" {
		q.Set("report_name_substring", nameSubstring)
	}
	p := reportsPath(orgID)
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	var out []reportListItemAPI
	if err := c.doJSON(ctx, http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FindReportIDByName returns the ID of the report with exactly this name in a
// folder, or "" when there is none. When several share the name, which an
// update can bring about, the most recently created one wins.
func (c *Client) FindReportIDByName(ctx context.Context, orgID, folderID, name string) (string, error) {
	rows, err := c.listReports(ctx, orgID, folderID, name)
	if err != nil {
		return "", err
	}
	id, created := "", int64(-1)
	for _, r := range rows {
		if r.Name == name && (folderID == "" || r.FolderID == folderID) && r.CreatedAt > created {
			id, created = r.ReportID, r.CreatedAt
		}
	}
	return id, nil
}

// ReportNameTaken reports whether a report other than exceptID has this name
// in the folder.
func (c *Client) ReportNameTaken(ctx context.Context, orgID, folderID, name, exceptID string) (bool, error) {
	rows, err := c.listReports(ctx, orgID, folderID, name)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Name == name && r.FolderID == folderID && r.ReportID != exceptID {
			return true, nil
		}
	}
	return false, nil
}

// GetReportFolder returns the folder that holds a report, found in the list
// since a GET does not carry it, or "" when the list does not show it.
func (c *Client) GetReportFolder(ctx context.Context, orgID, id, name string) (string, error) {
	rows, err := c.listReports(ctx, orgID, "", name)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.ReportID == id {
			return r.FolderID, nil
		}
	}
	return "", nil
}

// GetReport reads a report. It returns (nil, nil) when absent.
func (c *Client) GetReport(ctx context.Context, orgID, id string) (*ReportAPI, error) {
	var out ReportAPI
	if err := c.doJSON(ctx, http.MethodGet, reportPath(orgID, id), nil, &out); err != nil {
		if isReportNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &out, nil
}

// UpdateReport replaces a report's definition. The folder is not changed;
// MoveReport does that.
func (c *Client) UpdateReport(ctx context.Context, orgID, id string, req ReportAPI) error {
	return c.do(ctx, http.MethodPut, reportPath(orgID, id), req)
}

// MoveReport moves a report into another reports folder.
func (c *Client) MoveReport(ctx context.Context, orgID, id, dstFolderID string) error {
	body := map[string]any{"report_ids": []string{id}, "dst_folder_id": dstFolderID}
	return c.do(ctx, http.MethodPatch, reportsPath(orgID)+"/move", body)
}

// DeleteReport removes a report. A missing one is not an error.
func (c *Client) DeleteReport(ctx context.Context, orgID, id string) error {
	if err := c.do(ctx, http.MethodDelete, reportPath(orgID, id), nil); err != nil {
		if isReportNotFound(err) {
			return nil
		}
		return err
	}
	return nil
}
