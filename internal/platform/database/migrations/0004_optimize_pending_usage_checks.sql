CREATE OR REPLACE FUNCTION olp.has_pending_resource_usage_before_code_paid(owner uuid) RETURNS boolean
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
    has_resource boolean;
    has_batch boolean;
    a olp.aggregate_budget_accounts;
    e olp.end_user_accounts;
    projects uuid[];
    attr jsonb;
BEGIN
    has_resource := EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage);
    has_batch := EXISTS(SELECT 1 FROM olp.batch_pending_subjects);
    IF NOT has_resource AND NOT has_batch THEN
        RETURN false;
    END IF;
    IF has_resource AND (
        EXISTS(SELECT 1 FROM olp.api_keys k JOIN olp.provider_resource_pending_usage p ON p.api_key_id = k.id WHERE k.budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE api_key_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE provider_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE slot_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE pinned_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE leg_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.pending_resource_recorded_owners WHERE budget_owner_id = owner)
    ) THEN
        RETURN true;
    END IF;
    IF has_batch AND (
        EXISTS(SELECT 1 FROM olp.api_keys k JOIN olp.batch_pending_subjects p ON p.api_key_id = k.id WHERE k.budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE provider_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE slot_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE pinned_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE leg_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_recorded_owners WHERE budget_owner_id = owner)
    ) THEN
        RETURN true;
    END IF;
    SELECT * INTO a FROM olp.aggregate_budget_accounts WHERE id = owner;
    IF FOUND THEN
        IF a.installation_id IS NOT NULL THEN
            RETURN true;
        ELSIF a.organization_id IS NOT NULL THEN
            SELECT array_agg(id) INTO projects FROM olp.projects WHERE organization_id = a.organization_id;
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE project_id = ANY(projects)))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = ANY(projects))) THEN
                RETURN true;
            END IF;
        ELSIF a.project_id IS NOT NULL AND a.attribution_key IS NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE project_id = a.project_id))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = a.project_id)) THEN
                RETURN true;
            END IF;
        ELSIF a.project_id IS NOT NULL THEN
            attr := jsonb_build_object(a.attribution_key, a.attribution_value);
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE project_id = a.project_id AND attribution @> attr))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = a.project_id AND attribution @> attr)) THEN
                RETURN true;
            END IF;
        ELSIF a.api_key_id IS NOT NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE api_key_id = a.api_key_id AND route_slug = a.route_slug))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = a.api_key_id AND route_slug = a.route_slug)) THEN
                RETURN true;
            END IF;
        END IF;
    END IF;
    SELECT * INTO e FROM olp.end_user_accounts WHERE id = owner;
    IF FOUND THEN
        IF e.api_key_id IS NOT NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE api_key_id = e.api_key_id AND end_user_digest = e.end_user_digest))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = e.api_key_id AND end_user_digest = e.end_user_digest)) THEN
                RETURN true;
            END IF;
        ELSE
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_usage WHERE api_key_project_id = e.project_id AND end_user_digest = e.end_user_digest))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_project_id = e.project_id AND end_user_digest = e.end_user_digest)) THEN
                RETURN true;
            END IF;
        END IF;
    END IF;
    RETURN false;
END
$$;

CREATE OR REPLACE FUNCTION olp.has_pending_retained_tokens(owner uuid) RETURNS boolean
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
    has_resource boolean;
    has_batch boolean;
    a olp.aggregate_budget_accounts;
    e olp.end_user_accounts;
    projects uuid[];
    attr jsonb;
BEGIN
    has_resource := EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens);
    has_batch := EXISTS(SELECT 1 FROM olp.batch_pending_subjects);
    IF NOT has_resource AND NOT has_batch THEN
        RETURN false;
    END IF;
    IF has_resource AND (
        EXISTS(SELECT 1 FROM olp.api_keys k JOIN olp.provider_resource_pending_tokens p ON p.api_key_id = k.id WHERE k.budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE api_key_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE provider_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE slot_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE pinned_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE leg_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.pending_token_recorded_owners WHERE budget_owner_id = owner)
    ) THEN
        RETURN true;
    END IF;
    IF has_batch AND (
        EXISTS(SELECT 1 FROM olp.api_keys k JOIN olp.batch_pending_subjects p ON p.api_key_id = k.id WHERE k.budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE budget_group_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE provider_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE slot_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE pinned_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE leg_route_id = owner)
        OR EXISTS(SELECT 1 FROM olp.batch_pending_recorded_owners WHERE budget_owner_id = owner)
    ) THEN
        RETURN true;
    END IF;
    SELECT * INTO a FROM olp.aggregate_budget_accounts WHERE id = owner;
    IF FOUND THEN
        IF a.installation_id IS NOT NULL THEN
            RETURN true;
        ELSIF a.organization_id IS NOT NULL THEN
            SELECT array_agg(id) INTO projects FROM olp.projects WHERE organization_id = a.organization_id;
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE project_id = ANY(projects)))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = ANY(projects))) THEN
                RETURN true;
            END IF;
        ELSIF a.project_id IS NOT NULL AND a.attribution_key IS NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE project_id = a.project_id))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = a.project_id)) THEN
                RETURN true;
            END IF;
        ELSIF a.project_id IS NOT NULL THEN
            attr := jsonb_build_object(a.attribution_key, a.attribution_value);
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE project_id = a.project_id AND attribution @> attr))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE project_id = a.project_id AND attribution @> attr)) THEN
                RETURN true;
            END IF;
        ELSIF a.api_key_id IS NOT NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE api_key_id = a.api_key_id AND route_slug = a.route_slug))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = a.api_key_id AND route_slug = a.route_slug)) THEN
                RETURN true;
            END IF;
        END IF;
    END IF;
    SELECT * INTO e FROM olp.end_user_accounts WHERE id = owner;
    IF FOUND THEN
        IF e.api_key_id IS NOT NULL THEN
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE api_key_id = e.api_key_id AND end_user_digest = e.end_user_digest))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_id = e.api_key_id AND end_user_digest = e.end_user_digest)) THEN
                RETURN true;
            END IF;
        ELSE
            IF (has_resource AND EXISTS(SELECT 1 FROM olp.provider_resource_pending_tokens WHERE api_key_project_id = e.project_id AND end_user_digest = e.end_user_digest))
               OR (has_batch AND EXISTS(SELECT 1 FROM olp.batch_pending_subjects WHERE api_key_project_id = e.project_id AND end_user_digest = e.end_user_digest)) THEN
                RETURN true;
            END IF;
        END IF;
    END IF;
    RETURN false;
END
$$;
