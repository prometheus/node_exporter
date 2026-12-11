# Examples

## Alerting rules

[`node-alerts.yml`](node-alerts.yml) contains sample Prometheus alerting rules for
common Linux host issues using `node_exporter` metrics.

The rules follow the Node Mixin guidance in [`docs/node-mixin`](../docs/node-mixin):
prefer predictive / actionable alerts (for example filesystem space filling up)
over noisy static thresholds when possible.

### Using the sample alerts

1. Ensure your `node_exporter` scrape job uses `job="node"`, or edit the
   selectors in the sample file to match your labels.
2. Add the file to Prometheus `rule_files`, for example:

```yaml
rule_files:
  - /etc/prometheus/node-alerts.yml
```

3. Reload Prometheus and review firing alerts before relying on them in
   production. Thresholds are starting points, not universal SLOs.

### Regenerating from the mixin

The checked-in YAML is produced from the mixin so newcomers can copy a plain
file without installing Jsonnet:

```bash
cd docs/node-mixin
jb install
make node_alerts.yaml
# then copy/normalize into examples/node-alerts.yml
```

For configurable dashboards and recording rules, use the mixin directly.
