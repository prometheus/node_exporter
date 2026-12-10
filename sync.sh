#git clone https://github.com/grafana/node_exporter && cd node_exporter
git remote add upstream https://github.com/prometheus/node_exporter
git fetch upstream --tags
git switch -c sync/upstream-v1.13.1 origin/master
git merge v1.13.1   # expect 7 conflicts

git checkout --theirs .github/workflows/golangci-lint.yml   # take upstream
git checkout --ours docs/node-mixin/jsonnetfile.json        # keep fork
git rm docs/node-mixin/alerts/alerts.libsonnet \
       docs/node-mixin/config.libsonnet \
       docs/node-mixin/dashboards/node.libsonnet \
       docs/node-mixin/dashboards/use.libsonnet \
       docs/node-mixin/lib/prom-mixin.libsonnet             # fork deleted these

git add -A && git commit --no-edit
git log -1 --format=%P   # expect 82aa2f53... and 0192dd89...
#git push origin sync/upstream-v1.13.1
