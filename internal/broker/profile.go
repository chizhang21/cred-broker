package broker

import "context"

// Profile takes one statement snapshot and never returns storage references.
// Both drivers serialize the same allowlist of public fields.
func (s Store) Profile(ctx context.Context, actor, catalog string) ([]byte, error) {
	var data []byte
	query := postgresProfile
	if s.local != nil {
		query = sqliteProfile
	}
	err := s.queries().row(ctx, query, actor, catalog).Scan(&data)
	return data, err
}

const postgresProfile = `
 SELECT json_build_object('userId',$1::uuid,
 'keys',coalesce((SELECT json_agg(json_build_object('gatewayId',gateway_id,'keyId',key_id))
    FROM gateway_keys WHERE owner_id=$1 AND active),'[]'),
 'targets',coalesce((SELECT json_agg(json_build_object('targetId',id,'gatewayId',gateway_id,'service',service,
    'operations',coalesce($2::jsonb -> t.id,'[]'::jsonb),
    'discoveryEnabled',EXISTS(SELECT FROM discovery_targets d WHERE d.id=t.id)))
    FROM targets t WHERE mode='Personal' AND gateway_id IN (SELECT gateway_id FROM gateway_keys WHERE owner_id=$1 AND active)),'[]'),
 'credentials',coalesce((SELECT json_agg(json_build_object('credentialId',id,'targetId',target_id,'name',name,'version',version,'status',status))
    FROM credentials WHERE owner_id=$1),'[]'),
 'bindings',coalesce((SELECT json_agg(json_build_object('gatewayId',gateway_id,'keyId',key_id,'targetId',target_id,'operation',operation,'credentialId',credential_id))
    FROM bindings WHERE owner_id=$1),'[]'),
 'discoveryBindings',coalesce((SELECT json_agg(json_build_object('gatewayId',gateway_id,'keyId',key_id,'targetId',target_id,'credentialId',credential_id))
    FROM discovery_bindings WHERE owner_id=$1),'[]'))`

const sqliteProfile = `
 SELECT json_object('userId',$1,
 'keys',json((SELECT json_group_array(json_object('gatewayId',gateway_id,'keyId',key_id))
    FROM gateway_keys WHERE owner_id=$1 AND active)),
 'targets',json((SELECT json_group_array(json_object('targetId',id,'gatewayId',gateway_id,'service',service,
    'operations',json(coalesce((SELECT e.value FROM json_each($2) e WHERE e.key=t.id),'[]')),
    'discoveryEnabled',json(CASE WHEN EXISTS(SELECT 1 FROM discovery_targets d WHERE d.id=t.id) THEN 'true' ELSE 'false' END)))
    FROM targets t WHERE mode='Personal' AND gateway_id IN (SELECT gateway_id FROM gateway_keys WHERE owner_id=$1 AND active))),
 'credentials',json((SELECT json_group_array(json_object('credentialId',id,'targetId',target_id,'name',name,'version',version,'status',status))
    FROM credentials WHERE owner_id=$1)),
 'bindings',json((SELECT json_group_array(json_object('gatewayId',gateway_id,'keyId',key_id,'targetId',target_id,'operation',operation,'credentialId',credential_id))
    FROM bindings WHERE owner_id=$1)),
 'discoveryBindings',json((SELECT json_group_array(json_object('gatewayId',gateway_id,'keyId',key_id,'targetId',target_id,'credentialId',credential_id))
    FROM discovery_bindings WHERE owner_id=$1)))`
