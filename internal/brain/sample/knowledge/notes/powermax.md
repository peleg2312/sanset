# PowerMax notes

- FA ports 1D:4 and 2D:4 on 0197 carry the Oracle SGs; keep new SGs off them (front-end busy above 60% most mornings).
- SG_ORA_PROD01 write latency normal is 0.6 ms; above 2 ms page the DBA on-call too.
- Unisphere uni02 restarts its performance collection after a failover: 10-15 minutes of no data is expected, not an outage.
