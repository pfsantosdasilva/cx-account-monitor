package dynamo

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

// Items of the incidents, one per account and rule:
//
//	pk=INC#<account_id> sk=RULE#<rule_id>
const (
	prefixIncident = "INC#"
	prefixRule     = "RULE#"
)

// IncidentsAPI is the subset of *dynamodb.Client used by Incidents.
type IncidentsAPI interface {
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// Incidents stores incidents in the single table.
type Incidents struct {
	client IncidentsAPI
	table  string
}

var _ incidents.Store = (*Incidents)(nil)

// NewIncidents returns the incident store of table.
func NewIncidents(client IncidentsAPI, table string) *Incidents {
	return &Incidents{client: client, table: table}
}

// Incidents implements incidents.Store. Expired items that DynamoDB has not
// deleted yet are returned too.
func (s *Incidents) Incidents(ctx context.Context, accountID string) ([]incidents.Incident, error) {
	var out []incidents.Incident
	pages := dynamodb.NewQueryPaginator(s.client, &dynamodb.QueryInput{
		TableName:                 aws.String(s.table),
		KeyConditionExpression:    aws.String("#pk = :pk"),
		ExpressionAttributeNames:  map[string]string{"#pk": AttrPK},
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(prefixIncident + accountID)},
		ConsistentRead:            aws.Bool(true),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb query incidents: %w", err)
		}
		for _, item := range page.Items {
			i, err := incidentOf(item)
			if err != nil {
				return nil, err
			}
			out = append(out, i)
		}
	}
	return out, nil
}

// Open implements incidents.Store. The item is replaced as a whole, so nothing
// of an earlier incident is left in it. Its announcement is staged in the outbox
// in the same transaction: both are written or neither.
func (s *Incidents) Open(ctx context.Context, i incidents.Incident) (bool, error) {
	item := key(prefixIncident+i.AccountID, prefixRule+i.RuleID)
	item["incident_id"] = str(i.ID)
	item["account_id"] = str(i.AccountID)
	item["rule_id"] = str(i.RuleID)
	item["severity"] = str(string(i.Severity))
	item["status"] = str(string(i.Status))
	item["summary"] = str(i.Summary)
	item["value"] = &types.AttributeValueMemberN{Value: strconv.FormatFloat(i.Value, 'g', -1, 64)}
	item["opened_at"] = str(i.OpenedAt.UTC().Format(lastSeenLayout))
	item[AttrTTL] = num(i.ExpiresAt.Unix())

	event, err := incidents.Detected(i)
	if err != nil {
		return false, err
	}
	// The incident must stay first: its cancellation reason is what tells a
	// refused open from a failure.
	err = transact(ctx, s.client, []types.TransactWriteItem{{Put: &types.Put{
		TableName: aws.String(s.table),
		Item:      item,
		ConditionExpression: aws.String("attribute_not_exists(#pk) OR #ttl <= :now_unix OR " +
			"(#status = :resolved AND #cooldown <= :now)"),
		ExpressionAttributeNames: map[string]string{
			"#pk": AttrPK, "#ttl": AttrTTL, "#status": "status", "#cooldown": "cooldown_until",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":now_unix": num(i.OpenedAt.Unix()),
			":now":      str(i.OpenedAt.UTC().Format(lastSeenLayout)),
			":resolved": str(string(incidents.Resolved)),
		},
	}}, {Put: &types.Put{TableName: aws.String(s.table), Item: outboxItem(event)}}})
	switch {
	case err == nil:
		return true, nil
	case firstConditionFailed(err):
		return false, nil
	}
	return false, fmt.Errorf("dynamodb open incident: %w", err)
}

// Resolve implements incidents.Store.
func (s *Incidents) Resolve(ctx context.Context, i incidents.Incident) (bool, error) {
	return s.updateOpen(ctx, "resolve incident", i,
		"SET #status = :status, #resolved = :resolved, #cooldown = :cooldown, #ttl = :ttl",
		map[string]string{"#resolved": "resolved_at", "#cooldown": "cooldown_until"},
		map[string]types.AttributeValue{
			":status":   str(string(i.Status)),
			":resolved": str(i.ResolvedAt.UTC().Format(lastSeenLayout)),
			":cooldown": str(i.CooldownUntil.UTC().Format(lastSeenLayout)),
		})
}

// Extend implements incidents.Store.
func (s *Incidents) Extend(ctx context.Context, i incidents.Incident) (bool, error) {
	return s.updateOpen(ctx, "extend incident", i, "SET #ttl = :ttl",
		map[string]string{}, map[string]types.AttributeValue{})
}

// updateOpen updates the item of i only while it holds that same incident, still
// open. It adds what the condition and the TTL need to names and values.
func (s *Incidents) updateOpen(ctx context.Context, op string, i incidents.Incident, update string,
	names map[string]string, values map[string]types.AttributeValue,
) (bool, error) {
	names["#status"], names["#id"], names["#ttl"] = "status", "incident_id", AttrTTL
	values[":open"], values[":id"], values[":ttl"] = str(string(incidents.Open)), str(i.ID), num(i.ExpiresAt.Unix())
	_, err := s.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 aws.String(s.table),
		Key:                       key(prefixIncident+i.AccountID, prefixRule+i.RuleID),
		UpdateExpression:          aws.String(update),
		ConditionExpression:       aws.String("#status = :open AND #id = :id"),
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: values,
	})
	return changed(op, err)
}

// changed reads the result of a conditional write: a failed condition means that
// there was nothing left to do.
func changed(op string, err error) (bool, error) {
	var failed *types.ConditionalCheckFailedException
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &failed):
		return false, nil
	}
	return false, fmt.Errorf("dynamodb %s: %w", op, err)
}

// incidentOf reads an incident item.
func incidentOf(item map[string]types.AttributeValue) (incidents.Incident, error) {
	i := incidents.Incident{
		ID:        stringAttr(item, "incident_id"),
		AccountID: stringAttr(item, "account_id"),
		RuleID:    stringAttr(item, "rule_id"),
		Severity:  rules.Severity(stringAttr(item, "severity")),
		Status:    incidents.Status(stringAttr(item, "status")),
		Summary:   stringAttr(item, "summary"),
		ExpiresAt: time.Unix(int64(intAttr(item, AttrTTL)), 0).UTC(),
	}
	if v, ok := item["value"].(*types.AttributeValueMemberN); ok {
		value, err := strconv.ParseFloat(v.Value, 64)
		if err != nil {
			return i, fmt.Errorf("incident value: %w", err)
		}
		i.Value = value
	}
	for name, at := range map[string]*time.Time{
		"opened_at": &i.OpenedAt, "resolved_at": &i.ResolvedAt, "cooldown_until": &i.CooldownUntil,
	} {
		v := stringAttr(item, name)
		if v == "" {
			continue
		}
		t, err := time.Parse(lastSeenLayout, v)
		if err != nil {
			return i, fmt.Errorf("incident %s: %w", name, err)
		}
		*at = t
	}
	return i, nil
}
