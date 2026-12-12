# Workspace navigation presentation

The workspace can order navigation groups independently of the admitted menu
tree. The optional `left.navigation.groups` field carries presentation data in
the existing layout response. Core does not resolve these references or change
application admission, route identity, scope, menu parameters or permissions.

```yaml
left:
  navigation:
    presentation: sections
    groups:
      - id: review
        title: Review
        icon: lucide:chart-no-axes-column
        items:
          - providerIdentity: example-publisher
            applicationId: library
            menuPath: [records, list]
            title: Record list
```

`providerIdentity`, `applicationId` and each segment of `menuPath` identify the
original menu. An omitted provider identity refers to an application whose
provider identity is empty; it is not a wildcard. `title` is an optional display
alias. No action, resource URI, permission or input can be declared by a reference.

The host resolves references against its current visible, admitted layout. It
omits unavailable references and groups with no visible entries and invokes the
original application action with its original menu path and scope. A personal
menu label retains precedence over a configured alias. The grouping does not
rewrite saved routes or user visibility preferences. Applications not mentioned
in the group configuration remain available through the host's existing
application navigation. Omitting groups preserves the original presentation.
