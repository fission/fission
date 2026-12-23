// Workflow step fixture: echoes a hop counter so chained Task states can
// prove data threads through the run document ({"hops":N} in, {"hops":N+1} out).
module.exports = async function (context) {
    const body = context.request.body || {};
    const hops = typeof body === 'object' && Number.isInteger(body.hops) ? body.hops : 0;
    const keys = Array.isArray(body.keys) ? body.keys : [];
    const key = context.request.headers['x-fission-workflow-attempt-key'];
    if (key) keys.push(key);
    return {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ hops: hops + 1, msg: 'hello', keys }),
    };
};
