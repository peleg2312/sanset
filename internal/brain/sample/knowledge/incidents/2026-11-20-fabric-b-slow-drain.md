# 2026-11-20 fabric B slow drain from esx-r07-15

Start 02:10, end 06:40. TxWait on mds-b-03 fc1/17 above 30%. Cause: HBA firmware on esx-r07-15 (vmhba3) stuck after a driver update; credit loss every few minutes.
Fix: host into maintenance, HBA firmware 14.2.455.0, reboot. Lesson: after HBA driver updates, check TxWait on the host's F-ports for a day.
