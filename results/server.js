// Results dashboard: reads sample status and results straight from the LIMS database.
const express = require('express');
const os = require('os');
const path = require('path');
const { Pool } = require('pg');

const pool = new Pool({
  host: process.env.DB_HOST || 'postgres',
  database: process.env.DB_NAME || 'lab',
  user: process.env.DB_USER || 'lab',
  password: process.env.DB_PASSWORD || 'lab',
  connectionTimeoutMillis: 3000,
});
pool.on('error', (err) => console.error('postgres pool error:', err.message));

const app = express();
app.use(express.static(path.join(__dirname, 'public')));

app.get('/api/summary', async (_req, res) => {
  try {
    const [samples, statuses, instruments] = await Promise.all([
      pool.query(`SELECT sample_code, sample_type, assay, status, result, analyzer,
                         received_at, completed_at
                    FROM samples ORDER BY id DESC LIMIT 50`),
      pool.query(`SELECT status, count(*)::int AS n FROM samples GROUP BY status`),
      pool.query(`SELECT analyzer, count(*)::int AS n,
                         round(avg(extract(epoch FROM completed_at - received_at)))::int AS avg_tat_s
                    FROM samples WHERE completed_at IS NOT NULL
                   GROUP BY analyzer ORDER BY analyzer`),
    ]);
    res.json({
      samples: samples.rows,
      statuses: Object.fromEntries(statuses.rows.map((r) => [r.status, r.n])),
      instruments: instruments.rows,
      pod: os.hostname(),
    });
  } catch (err) {
    console.error(err.message);
    res.status(503).json({ error: err.message });
  }
});

app.get('/healthz', (_req, res) => res.send('ok'));
app.get('/readyz', async (_req, res) => {
  try {
    await pool.query('SELECT 1');
    res.send('ready');
  } catch (err) {
    res.status(503).send(`not ready: ${err.message}`);
  }
});

const port = process.env.PORT || 3000;
const server = app.listen(port, () => console.log(`results dashboard listening on ${port}`));

process.on('SIGTERM', () => {
  console.log('SIGTERM received, closing');
  server.close(() => pool.end().then(() => process.exit(0)));
});
