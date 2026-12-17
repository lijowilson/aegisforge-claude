# AegisForge Python agent runtime image (untrusted cognition plane).
# It holds NO database handle, NO GitHub token and NO model API key.
FROM python:3.12-slim
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    AEGIS_AGENT_HOST=0.0.0.0 \
    AEGIS_AGENT_PORT=8090
WORKDIR /app
RUN useradd --create-home --uid 10001 agent
COPY pyproject.toml ./
COPY aegis_agent ./aegis_agent
RUN pip install . && rm -rf /root/.cache
USER agent
EXPOSE 8090
CMD ["python", "-m", "aegis_agent.main"]
