"""Run before starting the gateway: python seed_dashboard.py <isolated-e2e.sqlite>."""
import argparse
import sqlite3
from datetime import datetime, timedelta, timezone
from pathlib import Path


def seed(db, node_control_port):
    roles = dict(db.execute("SELECT username, role FROM users WHERE deleted_at IS NULL "
                            "AND username IN ('e2e_root','e2e_emp','e2e_common','e2e_admin')"))
    if roles != {"e2e_root": 100, "e2e_emp": 1, "e2e_common": 1, "e2e_admin": 10}:
        raise ValueError("Expected the isolated E2E account fixture")
    if node_control_port is not None:
        if not 1 <= node_control_port <= 65535:
            raise ValueError("Invalid node-control fixture port")
        db.execute("INSERT INTO options(key,value) VALUES('NodeControlServiceUrl',?) "
                   "ON CONFLICT(key) DO UPDATE SET value=excluded.value",
                   (f"https://127.0.0.1:{node_control_port}",))
    # Synthetic payment-enabled configuration for the redemption CRUD scenario.
    db.executemany("INSERT INTO options(key,value) VALUES(?,?) "
                   "ON CONFLICT(key) DO UPDATE SET value=excluded.value",
                   [("payment_setting.compliance_confirmed", "true"),
                    ("payment_setting.compliance_terms_version", "v1")])
    employee, = db.execute(
        "SELECT users.id FROM users JOIN employee_profiles ON users.id=employee_profiles.user_id "
        "WHERE username='e2e_emp' AND employee_profiles.status=1"
    ).fetchone()
    # The overview initially filters by date. Move only the mock channel's
    # aggregate to today when an old test database is reused.
    today = datetime.now(timezone(timedelta(hours=8))).replace(hour=0, minute=0, second=0, microsecond=0)
    db.execute("DELETE FROM platform_channel_daily_stats WHERE channel_id=? AND channel_name=?",
               (910001, "e2e_mockai"))
    db.execute("INSERT INTO platform_channel_daily_stats(stat_date,channel_id,channel_name,revenue_quota,"
               "cost_quota,record_count,cost_ratio_sum) VALUES(?,?,?,?,?,?,?)",
               (int(today.timestamp()), 910001, "e2e_mockai", 2256, 1040, 2, 1040 / 2256 * 2))
    db.execute("INSERT INTO users(username,password,role,status,inviter_id,used_quota,aff_code) "
               "VALUES('e2e_comm_customer','!',1,1,?,2256,'e2ecc') "
               "ON CONFLICT(username) DO NOTHING", (employee,))
    if not db.execute("SELECT 1 FROM users WHERE username='e2e_comm_customer' AND inviter_id=? "
                      "AND used_quota=2256 AND deleted_at IS NULL", (employee,)).fetchone():
        raise ValueError("Fixture customer conflicts with existing data")
    db.execute("INSERT INTO employee_commission_tiers(level,tier_group,threshold_usd,rate) "
               "VALUES(1,'e2e_commission',0,0.1) ON CONFLICT DO NOTHING")
    tier, = db.execute("SELECT id FROM employee_commission_tiers WHERE tier_group='e2e_commission' "
                       "AND level=1 AND rate=0.1").fetchone()
    baseline = 1706745600  # Fixed reset boundary between historical and current earnings.
    db.execute("INSERT INTO employee_tier_levels(user_id,tier_id,source,baseline_reset_at) "
               "VALUES(?,?,'manual',?) ON CONFLICT(user_id) DO UPDATE SET tier_id=excluded.tier_id, "
               "source=excluded.source, baseline_reset_at=excluded.baseline_reset_at", (employee, tier, baseline))
    columns = "stat_date,employee_user_id,revenue_quota,cost_quota,profit_quota,commission_quota,record_count"
    for day, revenue, cost, commission in [(baseline - 86400, 200, 100, 10), (baseline, 2056, 940, 112)]:
        values = (day, employee, revenue, cost, revenue - cost, commission, 1)
        db.execute(f"INSERT INTO employee_commission_daily_stats({columns}) VALUES(?,?,?,?,?,?,?) "
                   "ON CONFLICT(stat_date,employee_user_id) DO NOTHING", values)
        if day == baseline:
            db.execute(f"INSERT INTO employee_commission_reset_period_daily_stats(reset_started_at,{columns}) "
                       "VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(reset_started_at,stat_date,employee_user_id) DO NOTHING",
                       (baseline, *values))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("database", type=Path)
    parser.add_argument("--node-control-port", type=int, help="Port of the local mTLS node_control.py fixture")
    args = parser.parse_args()
    with sqlite3.connect(args.database.resolve().as_uri() + "?mode=rw", uri=True) as db:
        seed(db, args.node_control_port)
