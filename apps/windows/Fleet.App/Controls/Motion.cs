// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Controls;

/// <summary>
/// Everything that moves in the app. Things are where they belong at once, only the way there is
/// shown, by the compositor and not by the window's own thread. Who wants no motion gets none.
/// </summary>
internal static class Motion
{
    public const int Row = 140, Page = 160, Side = 220;

    private static Compositor? made;
    private static Compositor Compositor => made ??= CompositionTarget.GetCompositorForCurrentThread();
    /// <summary>Fast at first, then it settles; nothing goes too far and comes back.</summary>
    private static CompositionEasingFunction Ease => Compositor.CreateCubicBezierEasingFunction(new Vector2(0.2f, 0), new Vector2(0, 1));

    private static Visual? Of(UIElement? item)
    {
        if (item is null) return null;
        ElementCompositionPreview.SetIsTranslationEnabled(item, true);
        return ElementCompositionPreview.GetElementVisual(item);
    }

    private static void Move(Visual visual, Vector3 from, int time)
    {
        var way = Compositor.CreateVector3KeyFrameAnimation();
        way.InsertKeyFrame(0, from);
        way.InsertKeyFrame(1, Vector3.Zero, Ease);
        way.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Translation", way);
    }

    private static void Fade(Visual visual, float from, float to, int time)
    {
        var fade = Compositor.CreateScalarKeyFrameAnimation();
        fade.InsertKeyFrame(0, from);
        fade.InsertKeyFrame(1, to, Compositor.CreateLinearEasingFunction());
        fade.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Opacity", fade);
    }

    /// <summary>Something new appears from a little beside its place. Without motion it only fades in.</summary>
    public static void Enter(UIElement? item, double x, double y, int time)
    {
        if (Of(item) is not { } visual) return;
        if (Paint.Moves && (x != 0 || y != 0)) Move(visual, new Vector3((float)x, (float)y, 0), time);
        Fade(visual, 0, 1, Paint.Moves ? time : 100);
    }

    /// <summary>Glides to its place from beside it.</summary>
    public static void Come(UIElement item, double x, int time) { if (Paint.Moves && Of(item) is { } visual) Move(visual, new Vector3((float)x, 0, 0), time); }

    /// <summary>Turns around its middle as long as it is there.</summary>
    public static void Spin(UIElement item, float middle)
    {
        if (!Paint.Moves || Of(item) is not { } visual) return;
        visual.CenterPoint = new Vector3(middle, middle, 0);
        var turn = Compositor.CreateScalarKeyFrameAnimation();
        turn.InsertKeyFrame(1, 360, Compositor.CreateLinearEasingFunction());
        turn.Duration = TimeSpan.FromSeconds(0.9);
        turn.IterationBehavior = AnimationIterationBehavior.Forever;
        visual.StartAnimation("RotationAngleInDegrees", turn);
    }

    /// <summary>What is said about something else now.</summary>
    public static void Refresh(UIElement? item) { if (Of(item) is { } visual) Fade(visual, 0.25f, 1, 120); }

    /// <summary>Leaves to the side; then it can go.</summary>
    public static void Leave(UIElement item, double x, int time, Action gone)
    {
        if (!Paint.Moves || Of(item) is not { } visual) { gone(); return; }
        var batch = Compositor.CreateScopedBatch(CompositionBatchTypes.Animation);
        var way = Compositor.CreateVector3KeyFrameAnimation();
        way.InsertKeyFrame(1, new Vector3((float)x, 0, 0), Ease);
        way.Duration = TimeSpan.FromMilliseconds(time);
        visual.StartAnimation("Translation", way);
        batch.End();
        batch.Completed += (_, _) => gone();
    }
}

/// <summary>A number on its way to a new value: figures roll and gauges glide. All of them share one clock, which runs only while something moves.</summary>
internal sealed class Glide(Action<double> draw, int time = 300)
{
    private static readonly HashSet<Glide> Moving = [];
    private readonly Action<double> show = draw;
    private readonly int lasts = time;
    private double from, to;
    private long begun;

    public double Now { get; private set; }

    /// <summary>Goes there, or is there at once.</summary>
    public void To(double value, bool atOnce = false)
    {
        if (atOnce || !Paint.Moves || Math.Abs(value - Now) < 0.0005)
        {
            Moving.Remove(this);
            (Now, to) = (value, value);
            show(value);
            return;
        }
        if (value == to && Moving.Contains(this)) return;
        (from, to, begun) = (Now, value, Environment.TickCount64);
        if (Moving.Count == 0) CompositionTarget.Rendering += Tick;
        Moving.Add(this);
    }

    private static void Tick(object? sender, object args)
    {
        foreach (var one in Moving.ToList())
        {
            var part = Math.Clamp((Environment.TickCount64 - one.begun) / (double)one.lasts, 0, 1);
            one.Now = part >= 1 ? one.to : one.from + (one.to - one.from) * (1 - Math.Pow(1 - part, 3));
            if (part >= 1) Moving.Remove(one);
            one.show(one.Now);
        }
        if (Moving.Count == 0) CompositionTarget.Rendering -= Tick;
    }
}
