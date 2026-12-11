"""Issue #51's timing part on Graphiti (graphiti-core), the open-source
engine behind Zep, with a local Neo4j: an episode that 10,000 facts depend
on, then one remove_episode. The story part is demo.py (run.sh runs both).

Environment (see README.md): NEO4J_URI, NEO4J_PASSWORD, OLLAMA_URL,
LLM_URL, LLM_API_KEY, LLM_MODEL, EMBED_MODEL. Telemetry is switched off
before the import.
"""

import asyncio
import logging
import os
import statistics
import time
from datetime import datetime, timezone

os.environ["GRAPHITI_TELEMETRY_ENABLED"] = "false"  # it reports to PostHog by default
os.environ.setdefault("EMBEDDING_DIM", "768")  # nomic-embed-text

from graphiti_core import Graphiti  # noqa: E402
from graphiti_core.cross_encoder.openai_reranker_client import OpenAIRerankerClient  # noqa: E402
from graphiti_core.edges import EntityEdge, EpisodicEdge  # noqa: E402
from graphiti_core.embedder.openai import OpenAIEmbedder, OpenAIEmbedderConfig  # noqa: E402
from graphiti_core.llm_client.config import LLMConfig  # noqa: E402
from graphiti_core.llm_client.openai_generic_client import OpenAIGenericClient  # noqa: E402
from graphiti_core.nodes import EntityNode, EpisodeType, EpisodicNode  # noqa: E402
from graphiti_core.utils.bulk_utils import add_nodes_and_edges_bulk  # noqa: E402

# Neo4j prints every schema notice as a warning; keep the output readable.
logging.getLogger("neo4j").setLevel(logging.ERROR)
logging.getLogger("graphiti_core.driver.neo4j_driver").setLevel(logging.CRITICAL)
# Graphiti's own notices ("Materialized 1 dangling edge endpoint ...") say nothing about the test.
logging.getLogger("graphiti_core").setLevel(logging.ERROR)

OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434") + "/v1"
# The chat model may live on another OpenAI-compatible server (LLM_URL);
# embeddings always come from Ollama, so search behaves the same in every run.
LLM_URL = os.environ.get("LLM_URL", OLLAMA)
LLM_KEY = os.environ.get("LLM_API_KEY", "ollama")
LLM = os.environ.get("LLM_MODEL", "qwen2.5:7b")
EMB = os.environ.get("EMBED_MODEL", "nomic-embed-text")
N = int(os.environ.get("N", "10000"))
RUNS = int(os.environ.get("RUNS", "3"))


def graphiti():
    # The local-model setup from Graphiti's README ("Using Graphiti with Ollama").
    llm_config = LLMConfig(api_key=LLM_KEY, model=LLM, small_model=LLM, base_url=LLM_URL)
    llm = OpenAIGenericClient(config=llm_config)
    return Graphiti(
        os.environ.get("NEO4J_URI", "bolt://127.0.0.1:7687"),
        "neo4j",
        os.environ["NEO4J_PASSWORD"],
        llm_client=llm,
        embedder=OpenAIEmbedder(
            config=OpenAIEmbedderConfig(api_key="ollama", embedding_model=EMB, embedding_dim=768, base_url=OLLAMA)
        ),
        cross_encoder=OpenAIRerankerClient(client=llm, config=llm_config),
    )


async def facts(g, group):
    """Every fact (entity edge) Graphiti holds in a group, read from Neo4j."""
    rows, _, _ = await g.driver.execute_query(
        "MATCH (a:Entity)-[e:RELATES_TO {group_id: $g}]->(b:Entity) "
        "RETURN e.fact AS fact, e.episodes AS episodes, e.invalid_at AS invalid_at, e.expired_at AS expired_at "
        "ORDER BY fact",
        g=group,
    )
    return rows


async def timing(g, run):
    """remove_episode of an episode that N facts depend on.

    Building N facts through add_episode would take N LLM extractions
    (hours with a local model), so they are written with Graphiti's own bulk
    writer, in Graphiti's own schema, with a ready-made embedding. The delete
    is Graphiti's real remove_episode.
    """
    group = f"timing-{run}"
    now = datetime.now(timezone.utc)
    vec = [0.01] * 768
    ep = EpisodicNode(name="B2", group_id=group, source=EpisodeType.text, source_description="web page",
                      content="source with many dependants", valid_at=now, created_at=now)
    shared = EntityNode(name="peanut-free", group_id=group, name_embedding=vec, labels=["Entity"], created_at=now)
    nodes, edges, mentions = [shared], [], []
    for i in range(N):
        batch = EntityNode(name=f"satay batch {i}", group_id=group, name_embedding=vec, labels=["Entity"], created_at=now)
        nodes.append(batch)
        edges.append(EntityEdge(group_id=group, source_node_uuid=batch.uuid, target_node_uuid=shared.uuid,
                                name="IS", fact=f"fact {i}: satay batch {i} is peanut-free", fact_embedding=vec,
                                episodes=[ep.uuid], created_at=now, valid_at=now))
    ep.entity_edges = [e.uuid for e in edges]
    for nd in nodes:
        mentions.append(EpisodicEdge(group_id=group, source_node_uuid=ep.uuid, target_node_uuid=nd.uuid, created_at=now))
    t0 = time.perf_counter()
    await add_nodes_and_edges_bulk(g.driver, [ep], mentions, nodes, edges, g.embedder)
    build = time.perf_counter() - t0
    t0 = time.perf_counter()
    await g.remove_episode(ep.uuid, group_id=group)
    took = time.perf_counter() - t0
    left = len(await facts(g, group))
    print(f"  Run {run}: deleting a source with {N:,} facts took {took:.1f} s   "
          f"(facts left: {left}; writing them took {build:.0f} s)")
    return took


async def main():
    g = graphiti()
    try:
        await g.build_indices_and_constraints()
        print(f"PART 2: HOW LONG DOES DELETING A BIG SOURCE TAKE?\n{'-' * 60}")
        times = [await timing(g, r) for r in range(1, RUNS + 1)]
        print(f"  Middle of {RUNS} runs: {statistics.median(times):.1f} s")
    finally:
        await g.close()


asyncio.run(main())
